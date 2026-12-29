// Package flowshot 流程执行路径截图服务：用无头 Chromium 打开流程服务的 /flow-view 页面并导出 PNG。
//
// 与流程服务分开部署：Chromium 镜像大、截图占内存多，单独一个容器可避免影响正在执行的流程。
// 页面和截图函数（window.flowViewCapture）都由流程服务提供，改页面不需要重新发布本服务。
package flowshot

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/rs/zerolog/log"
)

const (
	// captureTimeout 单次截图（起浏览器、打开页面、画图、导出）的最长耗时
	captureTimeout = 30 * time.Second
	// compressTimeout 单次压缩的最长耗时
	compressTimeout = 15 * time.Second
	// maxConcurrent 同时截图的最大数量，每张图起一个浏览器，避免占满内存；超出的请求排队
	maxConcurrent = 2
)

// NewHandler 创建截图接口：GET /shot?share=<token>&trace_id=<trace_id>&sub_chain_id=<子链ID，可选>，返回 PNG。
// baseURL 为流程服务的内网地址，如 http://workflow:8686；只会打开该地址下的 /flow-view 页面，不接受调用方指定地址。
func NewHandler(baseURL string) (http.Handler, error) {
	base, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("流程服务地址 %q: %w", baseURL, err)
	}
	if (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" {
		return nil, fmt.Errorf("流程服务地址 %q 应为 http(s)://主机:端口", baseURL)
	}
	sem := make(chan struct{}, maxConcurrent)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /shot", func(w http.ResponseWriter, r *http.Request) {
		q := url.Values{}
		for _, k := range []string{"share", "trace_id", "sub_chain_id"} {
			if v := strings.TrimSpace(r.URL.Query().Get(k)); v != "" {
				q.Set(k, v)
			}
		}
		if q.Get("share") == "" {
			http.Error(w, "缺少分享 token", http.StatusBadRequest)
			return
		}
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-r.Context().Done():
			return
		}
		start := time.Now()
		img, err := capture(r.Context(), base.JoinPath("/flow-view").String()+"?"+q.Encode(), base.Hostname())
		if err != nil {
			log.Error().Err(err).Str("trace_id", q.Get("trace_id")).Dur("cost", time.Since(start)).Msg("capture flow-view failed")
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		out := compressPNG(r.Context(), img)
		log.Info().Str("trace_id", q.Get("trace_id")).Int("raw_bytes", len(img)).Int("bytes", len(out)).Dur("cost", time.Since(start)).Msg("flow-view captured")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(out)
	})
	return mux, nil
}

// capture 打开页面并调用页面自己的截图函数得到 PNG，与页面「显示图片」是同一张图。
// 每次新起一个浏览器，用完即关，不留常驻进程。
func capture(ctx context.Context, pageURL, host string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		// 容器里以普通用户运行，没有 Chromium 沙箱所需的权限；浏览器只打开流程服务的页面，并禁止访问其它域名
		chromedp.NoSandbox,
		// 服务器没有 GPU，不关掉时 Alpine 的 Chromium 会一直卡在初始化
		chromedp.DisableGPU,
		chromedp.Flag("host-resolver-rules", "MAP * ~NOTFOUND , EXCLUDE "+host),
		chromedp.WindowSize(1280, 900),
	)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()
	// 新版 Chromium 的部分事件字段 chromedp 不认识，会反复打印无害的解析错误；真正的失败由 Run 返回
	tabCtx, cancelTab := chromedp.NewContext(allocCtx, chromedp.WithErrorf(func(string, ...any) {}))
	defer cancelTab()

	var dataURL string
	err := chromedp.Run(tabCtx,
		chromedp.Navigate(pageURL),
		chromedp.Evaluate(`window.flowViewCapture()`, &dataURL, func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
			return p.WithAwaitPromise(true)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("页面截图: %w", err)
	}
	b64, ok := strings.CutPrefix(dataURL, "data:image/png;base64,")
	if !ok {
		return nil, errors.New("页面截图: 返回的不是 PNG")
	}
	img, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("页面截图: 解码 PNG: %w", err)
	}
	return img, nil
}

// compressPNG 用 pngquant 把 PNG 压到 256 色以减小体积，尺寸不变；没装或压缩失败时返回原图。
func compressPNG(ctx context.Context, img []byte) []byte {
	ctx, cancel := context.WithTimeout(ctx, compressTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pngquant", "256", "-")
	cmd.Stdin = bytes.NewReader(img)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		log.Warn().Err(err).Str("stderr", strings.TrimSpace(stderr.String())).Msg("pngquant failed, use original png")
		return img
	}
	return out
}
