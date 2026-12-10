package workflow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// TestInvokeWorkerFlowAPI_ResponseCheck 验证：HTTP 状态码非 2xx、响应体为空或不是 JSON、缺少 code 字段时都返回错误，
// 不能因为 code 默认值 0 被当成成功；只有 2xx 且 code=0 才算成功。
func TestInvokeWorkerFlowAPI_ResponseCheck(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "502 网关错误页", status: http.StatusBadGateway, body: "<html>502 Bad Gateway</html>", wantErr: "502"},
		{name: "500 但 code=0", status: http.StatusInternalServerError, body: `{"code":0,"data":{"responses":{"a":1}}}`, wantErr: "500"},
		{name: "200 空响应体", status: http.StatusOK, body: "", wantErr: "响应体为空"},
		{name: "200 非 JSON", status: http.StatusOK, body: "<html>ok</html>", wantErr: "解析"},
		{name: "200 缺少 code", status: http.StatusOK, body: `{"message":"x","data":{}}`, wantErr: "code"},
		{name: "200 业务失败", status: http.StatusOK, body: `{"code":1001,"message":"chain not found"}`, wantErr: "chain not found"},
		{name: "200 成功", status: http.StatusOK, body: `{"code":0,"message":"ok","data":{"responses":{"a":1}}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()

			var result map[string]any
			data, err := workflow.InvokeWorkerFlowAPI(context.Background(), "p", "test", srv.URL, "tok",
				&workflow.InvokeRequest{ChainKey: "k", Payload: map[string]any{}, Result: &result})
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("want error containing %q, got data=%v err=%v", c.wantErr, data, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if result["a"] != float64(1) {
				t.Fatalf("result not filled: %v", result)
			}
		})
	}
}

// TestNewWfWorkerFromRedisConfigAPI_ResponseCheck 验证：取 Redis 配置接口返回错误页、空体、非 JSON、缺 code 时直接报出接口错误，
// 不再被当成成功后用空配置去建连接。
func TestNewWfWorkerFromRedisConfigAPI_ResponseCheck(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "502 网关错误页", status: http.StatusBadGateway, body: "<html>502 Bad Gateway</html>", wantErr: "get redis config http status 502"},
		{name: "200 空响应体", status: http.StatusOK, body: "", wantErr: "get redis config 响应体为空"},
		{name: "200 非 JSON", status: http.StatusOK, body: "<html>ok</html>", wantErr: "get redis config 响应解析失败"},
		{name: "200 缺少 code", status: http.StatusOK, body: `{"data":{}}`, wantErr: "get redis config 响应缺少 code"},
		{name: "200 业务失败", status: http.StatusOK, body: `{"code":403,"message":"sign invalid"}`, wantErr: "sign invalid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()

			w, err := workflow.NewWfWorkerFromRedisConfigAPI(context.Background(), "p", "test", srv.URL, "tok")
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("want error containing %q, got worker=%v err=%v", c.wantErr, w, err)
			}
		})
	}
}
