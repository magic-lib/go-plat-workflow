package web

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// /api 接口的 JSON 响应按需 gzip 压缩。
// 原来只有页面与 /assets 静态资源压缩，接口 JSON 原样返回：例如编排页用的
// /api/nodes?full=true 有 300KB+，网络差时光下载就要 8 秒以上，压缩后只有 30KB 左右。
// 只在客户端支持 gzip、响应是 JSON、且首次写入的内容不小于 staticGzipMinSize 时压缩，
// 其余响应（非 JSON、已设置 Content-Encoding、空响应、小响应）原样透传。

var apiGzipWriterPool = sync.Pool{
	New: func() any {
		zw, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
		return zw
	},
}

// apiGzipMiddleware 对 /api/ 下的请求包一层按需压缩的 ResponseWriter。
func apiGzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || r.Method == http.MethodHead || !acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &apiGzipResponseWriter{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

// apiGzipResponseWriter 推迟到第一次 Write 时才决定是否压缩：
// 那时已知 Content-Type 与首块内容大小（writeJSON 一次写完整个响应体）。
type apiGzipResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool // 是否已向下游真正写出响应头
	decided     bool
	zw          *gzip.Writer
}

// WriteHeader 先记下状态码，等第一次 Write 决定好是否压缩后再写出。
func (g *apiGzipResponseWriter) WriteHeader(status int) {
	if g.wroteHeader || g.status != 0 {
		return
	}
	g.status = status
}

func (g *apiGzipResponseWriter) Write(p []byte) (int, error) {
	if !g.decided {
		g.decided = true
		if g.shouldGzip(len(p)) {
			h := g.Header()
			h.Set("Content-Encoding", "gzip")
			h.Del("Content-Length")
			zw := apiGzipWriterPool.Get().(*gzip.Writer)
			zw.Reset(g.ResponseWriter)
			g.zw = zw
		}
		g.flushHeader()
	}
	if g.zw != nil {
		return g.zw.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

// shouldGzip 判断本次响应是否压缩；无论结果如何都声明 Vary，避免代理把压缩/未压缩版本混用。
func (g *apiGzipResponseWriter) shouldGzip(firstChunk int) bool {
	h := g.Header()
	h.Add("Vary", "Accept-Encoding")
	if firstChunk < staticGzipMinSize || h.Get("Content-Encoding") != "" {
		return false
	}
	if g.status == http.StatusNoContent || g.status == http.StatusNotModified {
		return false
	}
	return strings.HasPrefix(h.Get("Content-Type"), "application/json")
}

func (g *apiGzipResponseWriter) flushHeader() {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	if g.status == 0 {
		g.status = http.StatusOK
	}
	g.ResponseWriter.WriteHeader(g.status)
}

// Flush 支持流式输出：先把已压缩的内容刷出再刷底层连接。
func (g *apiGzipResponseWriter) Flush() {
	if !g.decided {
		g.decided = true
		g.Header().Add("Vary", "Accept-Encoding")
		g.flushHeader()
	}
	if g.zw != nil {
		_ = g.zw.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 供 http.ResponseController 取到底层 ResponseWriter。
func (g *apiGzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

// finish 在 handler 返回后收尾：没写过响应体时补写响应头，压缩时关闭 gzip 流并归还到池。
func (g *apiGzipResponseWriter) finish() {
	if !g.wroteHeader && g.status != 0 {
		g.flushHeader()
	}
	if g.zw != nil {
		_ = g.zw.Close()
		g.zw.Reset(nil)
		apiGzipWriterPool.Put(g.zw)
		g.zw = nil
	}
}
