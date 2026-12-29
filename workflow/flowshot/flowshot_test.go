package flowshot

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
)

func TestNewHandlerBaseURL(t *testing.T) {
	for _, bad := range []string{"", "workflow:8686", "file:///etc/passwd", "http://"} {
		if _, err := NewHandler(bad); err == nil {
			t.Fatalf("base url %q should be rejected", bad)
		}
	}
	h, err := NewHandler("http://workflow:8686/")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shot?trace_id=t", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing share code = %d", rec.Code)
	}
}

func TestCompressPNG(t *testing.T) {
	// 压缩失败（输入不是 PNG）或没装 pngquant 时返回原数据，不影响出图
	if got := compressPNG(context.Background(), []byte("not png")); string(got) != "not png" {
		t.Fatalf("invalid png should be returned as is, got %q", got)
	}
	if _, err := exec.LookPath("pngquant"); err != nil {
		t.Skip("未安装 pngquant，跳过压缩测试")
	}
	src := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for i := range src.Pix {
		src.Pix[i] = byte(i * 31 % 251)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	out := compressPNG(context.Background(), buf.Bytes())
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != src.Bounds() || len(out) >= buf.Len() {
		t.Fatalf("bounds = %v, size %d -> %d", img.Bounds(), buf.Len(), len(out))
	}
}
