package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandleNodeMockFuncs(t *testing.T) {
	ws := &WebServer{}
	rec := httptest.NewRecorder()
	ws.handleNodeMockFuncs(rec, httptest.NewRequest(http.MethodGet, "/api/node-mock/funcs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var funcs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &funcs); err != nil || len(funcs) < 200 {
		t.Fatalf("funcs = %d, err = %v", len(funcs), err)
	}
}

func TestHandleNodeMockPreview(t *testing.T) {
	ws := &WebServer{}
	body := `{"config":{"mode":"fields","fields":[{"key":"id","source":"func","func":"uuid"},{"key":"m","type":"int64","source":"arg","value":"member_id"}]},
		"arguments":{"member_id":"42"},"responses":[{"key":"id","type":"string"},{"key":"exists","type":"bool"}],"count":3}`
	rec := httptest.NewRecorder()
	ws.handleNodeMockPreview(rec, httptest.NewRequest(http.MethodPost, "/api/node-mock/preview", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Samples  []map[string]any `json:"samples"`
		Warnings []string         `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Samples) != 3 || resp.Samples[0]["m"] != float64(42) {
		t.Fatalf("samples = %v", resp.Samples)
	}
	if len(resp.Warnings) != 1 || !strings.Contains(resp.Warnings[0], "exists") {
		t.Fatalf("warnings = %v", resp.Warnings)
	}
}

func TestHandleNodeMockPreviewErrors(t *testing.T) {
	ws := &WebServer{}
	for _, body := range []string{
		`{bad`,
		`{}`,
		`{"config":{"mode":"json","json":"{bad"}}`,
		`{"config":{"mode":"fields","fields":[{"key":"a","source":"func","func":"numerify"}]}}`,
	} {
		rec := httptest.NewRecorder()
		ws.handleNodeMockPreview(rec, httptest.NewRequest(http.MethodPost, "/api/node-mock/preview", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d", body, rec.Code)
		}
	}
}
