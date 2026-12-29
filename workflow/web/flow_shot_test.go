package web

import (
	"bytes"
	"context"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow/flowshot"
)

// newFlowShotServers 起页面服务（真实页面 + 假的分享数据接口）和指向它的截图服务，返回截图服务地址
func newFlowShotServers(t *testing.T, sharedStatus int) string {
	found := false
	for _, bin := range []string{"chromium", "chromium-browser", "google-chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if _, err := exec.LookPath(bin); err == nil {
			found = true
			break
		}
	}
	if !found {
		t.Skip("未安装 Chromium，跳过页面截图测试")
	}
	ws := &WebServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /flow-view", ws.serveFlowView)
	mux.HandleFunc("GET /assets/", ws.serveAssets)
	mux.HandleFunc("GET /api/flow-view/shared", func(w http.ResponseWriter, r *http.Request) {
		if sharedStatus != http.StatusOK {
			writeError(w, sharedStatus, "链接已失效")
			return
		}
		d := flowImageTestData()
		writeJSON(w, http.StatusOK, map[string]any{"trace_id": r.URL.Query().Get("trace_id"), "chain": d.Chain, "nodes": d.Nodes, "logs": d.Logs})
	})
	page := httptest.NewServer(mux)
	t.Cleanup(page.Close)
	h, err := flowshot.NewHandler(page.URL)
	if err != nil {
		t.Fatal(err)
	}
	shot := httptest.NewServer(h)
	t.Cleanup(shot.Close)
	return shot.URL
}

func TestFetchFlowShot(t *testing.T) {
	base := newFlowShotServers(t, http.StatusOK)
	body, err := fetchFlowShot(context.Background(), base, url.Values{"share": {"x"}, "trace_id": {"trace-1"}})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	// 页面图最窄 672px，按 2 倍导出
	b := img.Bounds()
	if b.Dx() < 1344 || b.Dy() < 600 {
		t.Fatalf("image too small: %v", b)
	}
	// 走过的节点边框为红色 #ef4444（压缩后略有偏差），确认画出了执行路径而不是空白图
	red := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if r, g, b, _ := img.At(x, y).RGBA(); r>>8 > 0xe0 && g>>8 < 0x50 && b>>8 < 0x50 {
				red++
			}
		}
	}
	if red < 1000 {
		t.Fatalf("trace highlight missing, red pixels = %d", red)
	}
}

func TestFetchFlowShotPageError(t *testing.T) {
	base := newFlowShotServers(t, http.StatusUnauthorized)
	_, err := fetchFlowShot(context.Background(), base, url.Values{"share": {"x"}})
	if err == nil || !strings.Contains(err.Error(), "链接已失效") {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderFlowImageShotAndFallback(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(status)
		_, _ = w.Write([]byte("shot"))
	}))
	defer srv.Close()
	t.Setenv("WF_FLOW_SHOT_URL", srv.URL+"/")
	req := httptest.NewRequest(http.MethodGet, "/api/flow-view/image?share=secret-token", nil)
	render := func(format string) (string, error) {
		img, err := renderFlowImage(req, flowImageTestData(), format)
		return string(img), err
	}
	if img, err := render("png"); err != nil || img != "shot" {
		t.Fatalf("png should come from shot service: %q, %v", img, err)
	}
	if img, _ := render("svg"); img == "shot" {
		t.Fatal("svg should not use shot service")
	}
	// 截图服务报错或连不上：退回 dot（本机没装 graphviz 时返回对应错误），不能把错误内容当图片返回
	status = http.StatusBadGateway
	if img, err := render("png"); img == "shot" || (err != nil && err != errFlowImageDotMissing) {
		t.Fatalf("should fallback to dot: %q, %v", img, err)
	}
	srv.Close()
	_, err := fetchFlowShot(context.Background(), srv.URL, req.URL.Query())
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error should not contain share token: %v", err)
	}
}
