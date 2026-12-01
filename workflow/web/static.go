package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
)

// 页面与 /assets 静态资源的输出：按内容生成 ETag 让浏览器缓存、支持 gzip 压缩。
// 原来每次都返回 no-store，且不压缩，网络差时每次打开页面都要重新下载近 800KB（common.js 单个就 600KB+）。
// 现在用 Cache-Control: no-cache —— 浏览器可以缓存，但每次都带 If-None-Match 回源校验：
// 内容没变返回 304（只有响应头），改了前端立即生效，不会出现强缓存导致改动不生效的问题。
const (
	// staticGzipMinSize 小于该大小的内容不压缩（压缩收益抵不过开销）
	staticGzipMinSize = 1024
)

// staticGzipCache 按 ETag 缓存压缩结果，避免每个请求都重新压缩大文件。
// key 为资源名，只保留该资源最新内容的一份（开发期磁盘热更新时内容变了 ETag 也会变，旧的直接覆盖）。
var staticGzipCache sync.Map // name -> *staticGzipEntry

type staticGzipEntry struct {
	etag string
	data []byte
}

// staticETag 按内容生成弱 ETag（同一内容的压缩/未压缩版本共用，弱校验即可）。
func staticETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `W/"` + hex.EncodeToString(sum[:8]) + `"`
}

// etagMatch 判断 If-None-Match 是否命中（支持多个值与 *；按弱比较忽略 W/ 前缀）。
func etagMatch(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" {
		return false
	}
	want := strings.TrimPrefix(etag, "W/")
	for _, v := range strings.Split(ifNoneMatch, ",") {
		v = strings.TrimSpace(v)
		if v == "*" || strings.TrimPrefix(v, "W/") == want {
			return true
		}
	}
	return false
}

// acceptsGzip 判断客户端是否接受 gzip（忽略显式 q=0 的情况）。
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(fields[0]), "gzip") {
			for _, f := range fields[1:] {
				if strings.ReplaceAll(strings.TrimSpace(f), " ", "") == "q=0" {
					return false
				}
			}
			return true
		}
	}
	return false
}

// gzipStatic 取 name 对应内容的 gzip 结果（按 ETag 命中缓存）。
func gzipStatic(name, etag string, data []byte) ([]byte, error) {
	if v, ok := staticGzipCache.Load(name); ok {
		if e := v.(*staticGzipEntry); e.etag == etag {
			return e.data, nil
		}
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	staticGzipCache.Store(name, &staticGzipEntry{etag: etag, data: buf.Bytes()})
	return buf.Bytes(), nil
}

// writeStatic 输出页面或静态资源：设置 ETag 与 Cache-Control: no-cache，命中 If-None-Match 返回 304，
// 客户端支持时返回 gzip 压缩内容。name 用作压缩缓存的 key，需在所有静态内容中唯一。
func writeStatic(w http.ResponseWriter, r *http.Request, name, contentType string, data []byte) {
	etag := staticETag(data)
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", etag)
	h.Add("Vary", "Accept-Encoding")
	if etagMatch(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if len(data) >= staticGzipMinSize && acceptsGzip(r) {
		if gz, err := gzipStatic(name, etag, data); err == nil {
			h.Set("Content-Encoding", "gzip")
			_, _ = w.Write(gz)
			return
		}
		// 压缩失败（基本不会发生）退回原文输出
	}
	_, _ = w.Write(data)
}
