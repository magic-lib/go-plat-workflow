package workflow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// TestInvokeWorkerFlowAPI_Success 用本地模拟的 workflow 平台验证：请求地址、chain_key、payload 正确，
// 返回完整 data，且 Result 结构体按 data.responses 填充。
func TestInvokeWorkerFlowAPI_Success(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if want := "/api/project/proj/env/test/workflow/invoke"; r.Method != http.MethodPost || r.URL.Path != want {
			t.Errorf("request = %s %s, want POST %s", r.Method, r.URL.Path, want)
		}
		var body struct {
			ChainKey string         `json:"chain_key"`
			Payload  map[string]any `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		if body.ChainKey != "chain1" || body.Payload["mobile"] != "0770000000" {
			t.Errorf("request body = %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"responses":{"user_id":123},"trace":"abc"}}`))
	}))
	defer ts.Close()

	ret := struct {
		UserId int64 `json:"user_id"`
	}{}
	data, err := workflow.InvokeWorkerFlowAPI(context.Background(), "proj", "test", ts.URL, "tok", &workflow.InvokeRequest{
		ChainKey: "chain1",
		Payload:  map[string]any{"mobile": "0770000000"},
		Result:   &ret,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m, ok := data.(map[string]any); !ok || m["trace"] != "abc" {
		t.Errorf("data = %v, want trace=abc", data)
	}
	if ret.UserId != 123 {
		t.Errorf("result user_id = %d, want 123", ret.UserId)
	}
}
