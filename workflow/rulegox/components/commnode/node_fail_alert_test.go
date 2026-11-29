package commnode

import (
	"errors"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
)

func TestNodeFailAlertContent_Order(t *testing.T) {
	meta := &rulegox.ActivityMetaData{
		Project:       "zamloan2",
		Env:           "test",
		RootChainID:   "R000004",
		RootChainName: "只处理用户标签",
		TraceId:       "trace-1",
	}
	now := time.Date(2026, 11, 29, 2, 2, 17, 0, time.Local)
	got := nodeFailAlertContent(meta, "M7是否是K2用户", "N000018__0rjry", "span-1", errors.New("rpc error: 522"), now)
	want := "项目: zamloan2\n环境: test\n流程ID: R000004\n流程名称: 只处理用户标签\n节点ID: N000018__0rjry\n节点名称: M7是否是K2用户\nTraceId: trace-1\nSpanId: span-1\n错误信息: rpc error: 522\n时间: 2026-11-29 02:02:17"
	if got != want {
		t.Fatalf("content mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
}
