package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestServeAssetsGzipAndETag(t *testing.T) {
	ws := &WebServer{}
	want, err := os.ReadFile("assets/common.js")
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/assets/common.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	ws.serveAssets(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	h := rec.Header()
	if h.Get("Content-Encoding") != "gzip" || h.Get("Cache-Control") != "no-cache" || h.Get("ETag") == "" || h.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("unexpected headers: %v", h)
	}
	if rec.Body.Len() >= len(want) {
		t.Fatalf("gzip body %d not smaller than raw %d", rec.Body.Len(), len(want))
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("decompressed content mismatch, err=%v", err)
	}

	// 带上 ETag 再请求：内容未变返回 304，无响应体
	req2 := httptest.NewRequest(http.MethodGet, "/assets/common.js", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	req2.Header.Set("If-None-Match", h.Get("ETag"))
	rec2 := httptest.NewRecorder()
	ws.serveAssets(rec2, req2)
	if rec2.Code != http.StatusNotModified || rec2.Body.Len() != 0 {
		t.Fatalf("revalidate: status=%d body=%d", rec2.Code, rec2.Body.Len())
	}

	// 不支持 gzip 的客户端返回原文
	rec3 := httptest.NewRecorder()
	ws.serveAssets(rec3, httptest.NewRequest(http.MethodGet, "/assets/common.css", nil))
	css, _ := os.ReadFile("assets/common.css")
	if rec3.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec3.Body.Bytes(), css) {
		t.Fatal("plain response mismatch")
	}
	if rec3.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("content-type = %q", rec3.Header().Get("Content-Type"))
	}
}

func TestServeIndexETag(t *testing.T) {
	ws := &WebServer{}
	rec := httptest.NewRecorder()
	ws.serveIndex(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	etag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || etag == "" || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
	}
	req := httptest.NewRequest(http.MethodGet, "/?tab=nodes", nil)
	req.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	ws.serveIndex(rec2, req)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", rec2.Code)
	}
}

func TestEtagMatch(t *testing.T) {
	etag := `W/"abc"`
	cases := map[string]bool{
		"":             false,
		`W/"abc"`:      true,
		`"abc"`:        true,
		`"x", W/"abc"`: true,
		"*":            true,
		`W/"abd"`:      false,
	}
	for in, want := range cases {
		if got := etagMatch(in, etag); got != want {
			t.Errorf("etagMatch(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestAcceptsGzip(t *testing.T) {
	cases := map[string]bool{
		"":                  false,
		"gzip":              true,
		"deflate, gzip;q=1": true,
		"br, GZIP":          true,
		"gzip;q=0":          false,
		"identity":          false,
	}
	for in, want := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", in)
		if got := acceptsGzip(r); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", in, got, want)
		}
	}
}

// 浏览器只有拿到正确的类型才会显示 svg 图标
func TestServeAssetsSVGContentType(t *testing.T) {
	rec := httptest.NewRecorder()
	(&WebServer{}).serveAssets(rec, httptest.NewRequest(http.MethodGet, "/assets/logo.svg", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("status=%d type=%s", rec.Code, rec.Header().Get("Content-Type"))
	}
}
