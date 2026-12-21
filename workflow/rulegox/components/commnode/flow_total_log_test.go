package commnode

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
)

// flow_total 汇总日志：arguments 为流程入口参数，result 为最后一个节点的返回，node_id 留空、level=flow_total。
func TestPushFlowTotalNodeLog_ArgumentsAndResult(t *testing.T) {
	saver := &captureNodeLogSaver{}
	prevSaver := defaultNodeLogSaver
	SetNodeLogSaver(saver)
	defer SetNodeLogSaver(prevSaver)

	meta := &rulegox.ActivityMetaData{Project: "p1", Env: "test", TraceId: "t1", RootChainID: "R000001"}
	pushFlowTotalNodeLog(meta, 123, map[string]any{"order_id": "O1"}, map[string]any{"decision": "pass"}, nil)

	var rec *NodeLogDef
	deadline := time.Now().Add(3 * time.Second)
	for rec == nil && time.Now().Before(deadline) {
		saver.mu.Lock()
		if len(saver.logs) > 0 {
			rec = saver.logs[0]
		}
		saver.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if rec == nil {
		t.Fatal("flow_total log not saved")
	}
	if rec.Level != "flow_total" || rec.NodeID != "" || rec.DurationMs != 123 {
		t.Fatalf("unexpected summary fields: level=%q node_id=%q duration=%d", rec.Level, rec.NodeID, rec.DurationMs)
	}
	var args map[string]any
	if err := json.Unmarshal(rec.Arguments, &args); err != nil || args["order_id"] != "O1" {
		t.Fatalf("arguments = %s, err=%v", string(rec.Arguments), err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(rec.Result), &result); err != nil || result["decision"] != "pass" {
		t.Fatalf("result = %s, err=%v", rec.Result, err)
	}
}
