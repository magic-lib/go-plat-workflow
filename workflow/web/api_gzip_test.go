package web

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serveAPIGzip(t *testing.T, path, acceptEncoding string, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	rec := httptest.NewRecorder()
	apiGzipMiddleware(h).ServeHTTP(rec, req)
	return rec
}

func TestAPIGzipMiddleware_LargeJSONCompressed(t *testing.T) {
	body := `{"data":"` + strings.Repeat("x", 4096) + `"}`
	rec := serveAPIGzip(t, "/api/nodes", "gzip, deflate", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusCreated, map[string]string{"data": strings.Repeat("x", 4096)})
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", rec.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if string(got) != body {
		t.Fatalf("decompressed body mismatch, len=%d want %d", len(got), len(body))
	}
	if rec.Body.Len() >= len(body) {
		t.Fatalf("compressed size %d not smaller than %d", rec.Body.Len(), len(body))
	}
}

func TestAPIGzipMiddleware_PassThrough(t *testing.T) {
	large := strings.Repeat("x", 4096)
	cases := []struct {
		name   string
		path   string
		accept string
		h      http.HandlerFunc
		status int
		body   string
	}{
		{
			name: "client without gzip", path: "/api/nodes", accept: "",
			h:      func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, large) },
			status: http.StatusOK, body: `"` + large + `"`,
		},
		{
			name: "gzip q=0", path: "/api/nodes", accept: "gzip;q=0",
			h:      func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, large) },
			status: http.StatusOK, body: `"` + large + `"`,
		},
		{
			name: "small json", path: "/api/version", accept: "gzip",
			h: func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad"})
			},
			status: http.StatusBadRequest, body: `{"error":"bad"}`,
		},
		{
			name: "non json", path: "/api/flow-image", accept: "gzip",
			h: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "image/svg+xml")
				_, _ = w.Write([]byte(large))
			},
			status: http.StatusOK, body: large,
		},
		{
			name: "non api path", path: "/assets/common.js", accept: "gzip",
			h:      func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, large) },
			status: http.StatusOK, body: `"` + large + `"`,
		},
		{
			name: "empty body", path: "/api/nodes/N1", accept: "gzip",
			h:      func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) },
			status: http.StatusNoContent, body: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := serveAPIGzip(t, c.path, c.accept, c.h)
			if rec.Code != c.status {
				t.Fatalf("status = %d, want %d", rec.Code, c.status)
			}
			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("Content-Encoding = %q, want empty", got)
			}
			if rec.Body.String() != c.body {
				t.Fatalf("body mismatch, len=%d want %d", rec.Body.Len(), len(c.body))
			}
		})
	}
}
