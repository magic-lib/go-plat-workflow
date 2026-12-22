package rulegox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/rulego/rulego/api/types"
)

// flowEndResult：优先取结束节点在 Steps 里的返回；结束节点没有返回时用流程全局返回兜底。
func TestFlowEndResult(t *testing.T) {
	ctx := &paramx.FlowContext{
		Responses: map[string]any{"global": 1},
		Steps: map[paramx.StepId]*paramx.Step{
			"n2":  {Responses: map[string]any{"ok": true}},
			"end": {Responses: nil},
		},
	}
	if got := fmt.Sprint(flowEndResult(ctx, "n2")); got != "map[ok:true]" {
		t.Fatalf("step result = %s, want map[ok:true]", got)
	}
	if got := fmt.Sprint(flowEndResult(ctx, "end")); got != "map[global:1]" {
		t.Fatalf("end node without responses should fall back to global, got %s", got)
	}
	if got := fmt.Sprint(flowEndResult(ctx, "missing")); got != "map[global:1]" {
		t.Fatalf("unknown node should fall back to global, got %s", got)
	}
	if got := flowEndResult(ctx, ""); fmt.Sprint(got) != "map[global:1]" {
		t.Fatalf("empty end node should fall back to global, got %v", got)
	}
	if got := flowEndResult(nil, "n2"); got != nil {
		t.Fatalf("nil context should return nil, got %v", got)
	}
}

// 流程结束时 FlowCompletedHook 收到流程入口参数和最后一个节点（n2）的返回。
func TestStartWorkFlowCompletedHookGetsArgumentsAndLastResult(t *testing.T) {
	chainID := fmt.Sprint("flow_total_", time.Now().UnixNano())
	n2 := &types.RuleNode{Id: "n2", Type: "jsTransform", Name: "n2", Configuration: types.Configuration{
		"jsScript": "msg.steps = msg.steps || {}; msg.steps['n2'] = {responses: {decision: 'pass'}}; return {'msg':msg,'metadata':metadata,'msgType':msgType};",
	}}
	dsl := &types.RuleChain{
		RuleChain: types.RuleChainBaseInfo{ID: chainID, Name: chainID},
		Metadata: types.RuleMetadata{
			Nodes:       []*types.RuleNode{jsTransformNode("n1"), n2},
			Connections: []types.NodeConnection{{FromId: "n1", ToId: "n2", Type: types.Success}},
		},
	}
	type hookCall struct {
		args   map[string]any
		result any
		err    error
	}
	got := make(chan hookCall, 2)
	prev := FlowCompletedHook
	FlowCompletedHook = func(_ *ActivityMetaData, _ int64, arguments map[string]any, result any, runErr error) {
		got <- hookCall{args: arguments, result: result, err: runErr}
	}
	defer func() { FlowCompletedHook = prev }()

	err := StartWorkFlow(context.Background(), &ActivityFlowConfig{
		RootChainDSL: dsl,
		FlowContext: paramx.NewFlowContext(chainID, "trace", map[string]any{"order_id": "O1"}, func(key string, val any) (any, bool) {
			return val, false
		}),
		UseCache: true,
		EndFunc:  func(ctx context.Context, relationType string, param *paramx.FlowContext, err error) {},
	}, &ActivityMetaData{Env: "test", Project: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var call hookCall
	select {
	case call = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("FlowCompletedHook not called")
	}
	if call.err != nil {
		t.Fatalf("unexpected flow error: %v", call.err)
	}
	if fmt.Sprint(call.args["order_id"]) != "O1" {
		t.Fatalf("arguments = %v, want order_id=O1", call.args)
	}
	if fmt.Sprint(call.result) != "map[decision:pass]" {
		t.Fatalf("result = %v, want n2 responses map[decision:pass]", call.result)
	}
}
