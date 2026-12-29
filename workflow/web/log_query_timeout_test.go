package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestWriteLogQueryError(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, c := range []struct {
		ctx  context.Context
		code int
		msg  string
	}{
		{expired, http.StatusGatewayTimeout, "查询超过 30 秒已停止"},
		{context.Background(), http.StatusInternalServerError, "db down"},
	} {
		rec := httptest.NewRecorder()
		writeLogQueryError(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(c.ctx), errors.New("db down"))
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.msg) {
			t.Errorf("status=%d body=%s，期望 %d %s", rec.Code, rec.Body, c.code, c.msg)
		}
	}
}

// 页面不能从外网加载脚本和样式（外网卡住时整页空白），引用的本地文件都要随程序发布。
func TestPagesOnlyLoadLocalAssets(t *testing.T) {
	ref := regexp.MustCompile(`<(?:script|link)[^>]*(?:src|href)="([^"]+)"`)
	for _, page := range []string{"index.html", "orch.html", "flow_view.html"} {
		html, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ref.FindAllStringSubmatch(string(html), -1) {
			if _, err := webAssets.ReadFile(strings.TrimPrefix(m[1], "/")); err != nil {
				t.Errorf("%s 引用的 %s 不在程序里: %v", page, m[1], err)
			}
		}
	}
}
