package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 客户端把 no_wait 传给平台；需要返回值时强制改为等待执行完。
func TestInvokeWorkerFlowAPINoWait(t *testing.T) {
	var meta map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Metadata map[string]any `json:"metadata"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		meta = body.Metadata
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"trace_id":"t1"}}`))
	}))
	defer srv.Close()

	call := func(req *InvokeRequest) {
		t.Helper()
		if _, err := InvokeWorkerFlowAPI(context.Background(), "p", "test", srv.URL, "token", req); err != nil {
			t.Fatal(err)
		}
	}
	call(&InvokeRequest{ChainKey: "k", Metadata: InvokeMetadata{NoWait: true}})
	if meta["no_wait"] != true {
		t.Fatalf("no_wait 应传给平台: %v", meta)
	}
	call(&InvokeRequest{ChainKey: "k", Metadata: InvokeMetadata{NoWait: true}, Result: &map[string]any{}})
	if v, ok := meta["no_wait"]; ok && v != false {
		t.Fatalf("需要返回值时不应传 no_wait: %v", meta)
	}
}
