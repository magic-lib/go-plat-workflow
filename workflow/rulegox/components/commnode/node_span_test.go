package commnode

import (
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
)

func TestNewNodeSpanID_Unique(t *testing.T) {
	a, b := newNodeSpanID(), newNodeSpanID()
	if a == "" || b == "" || a == b {
		t.Fatalf("span id should be non-empty and unique: %q %q", a, b)
	}
}

// 同一节点、同一 trace 连续执行两次，节点日志的 span_id 必须不同（不能再按节点 ID 推导出固定值）。
func TestNodeSpanID_DiffersPerExecution(t *testing.T) {
	saver := &captureNodeLogSaver{}
	prevSaver := defaultNodeLogSaver
	SetNodeLogSaver(saver)
	defer SetNodeLogSaver(prevSaver)

	ruleEngine, err := rulego.New("node_span_per_exec", []byte(paramInputTestDSL))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	defer rulego.Del("node_span_per_exec")

	run := func() {
		flowCtx := paramx.NewFlowContext("R000001", "inst", map[string]any{"uid": "7", "channel": "web", "N000010__in": map[string]any{"phone": "138"}},
			func(key string, val any) (any, bool) { return val, key == "N000010__in" })
		md := types.NewMetadata()
		md.PutValue("project", "p1")
		md.PutValue("env", "test")
		md.PutValue("trace_id", "6ecdabd6-cba6-50aa-c584-5c90860ca78f")
		msg := types.NewMsg(0, "TEST", types.JSON, md, conv.String(flowCtx))
		done := make(chan struct{})
		ruleEngine.OnMsg(msg, types.WithOnEnd(func(types.RuleContext, types.RuleMsg, error, string) { close(done) }))
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout")
		}
	}
	run()
	run()

	deadline := time.Now().Add(3 * time.Second)
	var spans []string
	for time.Now().Before(deadline) {
		saver.mu.Lock()
		spans = spans[:0]
		for _, l := range saver.logs {
			if l.NodeID == "N000010__in" {
				spans = append(spans, l.SpanID)
			}
		}
		saver.mu.Unlock()
		if len(spans) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(spans) != 2 {
		t.Fatalf("want 2 node logs, got %d", len(spans))
	}
	if spans[0] == "" || spans[0] == spans[1] {
		t.Fatalf("span id should differ per execution: %v", spans)
	}
}
