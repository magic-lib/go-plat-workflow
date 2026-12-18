package commnode

import (
	"context"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-utils/templates"
	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
)

// runRootChainCallWithCtx 与 runRootChainCallChain 相同，但带上执行 context（用于注入节点 Mock）与可选的 chain_id 元数据。
func runRootChainCallWithCtx(t *testing.T, chainID string, goCtx context.Context, metaChainID string) (string, *paramx.FlowContext, error) {
	t.Helper()
	ruleEngine, err := rulego.New(chainID, []byte(rootChainCallTestDSL))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	defer rulego.Del(chainID)

	flowCtx := paramx.NewFlowContext("R000001", "inst", map[string]any{"uid": 7}, func(key string, val any) (any, bool) {
		return val, false
	})
	md := types.NewMetadata()
	md.PutValue("project", "p1")
	md.PutValue("env", "test")
	md.PutValue("trace_id", "trace-mock")
	md.PutValue("root_chain_id", "R000001")
	if metaChainID != "" {
		md.PutValue("chain_id", metaChainID)
	}
	msg := types.NewMsg(0, "TEST", types.JSON, md, conv.String(flowCtx))

	var (
		relation string
		data     string
		endErr   error
	)
	done := make(chan struct{})
	ruleEngine.OnMsg(msg, types.WithContext(goCtx), types.WithOnEnd(func(ctx types.RuleContext, m types.RuleMsg, err error, relationType string) {
		relation, data, endErr = relationType, m.GetData(), err
		close(done)
	}))
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout")
	}
	out := new(paramx.FlowContext)
	_ = conv.Unmarshal(data, out)
	return relation, out, endErr
}

func mockCtx(cfg *nodemock.Config) context.Context {
	return nodemock.WithConfigs(context.Background(), "R000001", map[string]*nodemock.Config{"N000009__call": cfg})
}

func TestNodeMock_ReplacesRealCall(t *testing.T) {
	fake := &fakeRootChainInvoker{resp: map[string]any{"score": 99}}
	SetRootChainInvoker(fake)
	defer SetRootChainInvoker(nil)

	relation, out, err := runRootChainCallWithCtx(t, "node_mock_ok",
		mockCtx(&nodemock.Config{Enabled: true, Mode: nodemock.ModeJSON, JSON: `{"score":1,"exists":true}`}), "")
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	if fake.invoked != 0 {
		t.Fatalf("real call must be skipped, invoked=%d", fake.invoked)
	}
	step := out.Steps["N000009__call"]
	if step == nil || step.Status != paramx.StepStatusSuccess {
		t.Fatalf("step = %+v", step)
	}
	resp := step.Responses.(map[string]any)
	if conv.String(resp["score"]) != "1" || resp["exists"] != true {
		t.Fatalf("responses = %v", resp)
	}
	// 入参照常解析，便于在日志里核对
	if conv.String(step.Arguments["user_id"]) != "7" {
		t.Fatalf("arguments = %v", step.Arguments)
	}
}

func TestNodeMock_Relation(t *testing.T) {
	fake := &fakeRootChainInvoker{}
	SetRootChainInvoker(fake)
	defer SetRootChainInvoker(nil)

	relation, _, err := runRootChainCallWithCtx(t, "node_mock_relation",
		mockCtx(&nodemock.Config{Enabled: true, Mode: nodemock.ModeJSON, JSON: `{}`, Relation: "Custom"}), "")
	if err != nil || relation != "Custom" {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	if fake.invoked != 0 {
		t.Fatalf("real call must be skipped")
	}
}

func TestNodeMock_GenerateFailure(t *testing.T) {
	fake := &fakeRootChainInvoker{}
	SetRootChainInvoker(fake)
	defer SetRootChainInvoker(nil)

	relation, out, err := runRootChainCallWithCtx(t, "node_mock_fail",
		mockCtx(&nodemock.Config{Enabled: true, Mode: nodemock.ModeTemplate, Template: `{"a": {{Name}}}`}), "")
	if relation != types.Failure || err == nil {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	if fake.invoked != 0 {
		t.Fatalf("real call must be skipped")
	}
	if step := out.Steps["N000009__call"]; step == nil || step.Status != paramx.StepStatusFail || step.Error == nil {
		t.Fatalf("step = %+v", step)
	}
}

func TestNodeMock_NotAppliedOutsideMockedRootChain(t *testing.T) {
	cfg := &nodemock.Config{Enabled: true, Mode: nodemock.ModeJSON, JSON: `{"score":1}`}
	cases := map[string]struct {
		ctx         context.Context
		metaChainID string
	}{
		"no_mock_ctx":   {context.Background(), ""},
		"in_sub_chain":  {mockCtx(cfg), "F000001"},
		"disabled_mock": {mockCtx(&nodemock.Config{Enabled: false, Mode: nodemock.ModeJSON, JSON: `{}`}), ""},
	}
	for name, c := range cases {
		fake := &fakeRootChainInvoker{resp: map[string]any{"score": 99}}
		SetRootChainInvoker(fake)
		_, out, err := runRootChainCallWithCtx(t, "node_mock_"+name, c.ctx, c.metaChainID)
		SetRootChainInvoker(nil)
		if err != nil || fake.invoked != 1 {
			t.Fatalf("%s: real call expected, invoked=%d err=%v", name, fake.invoked, err)
		}
		if resp := out.Steps["N000009__call"].Responses.(map[string]any); conv.String(resp["score"]) != "99" {
			t.Fatalf("%s: responses = %v", name, resp)
		}
	}
}

func TestMockRelation(t *testing.T) {
	ruleObj := templates.NewRuleExprEngine()
	stepMap := map[string]any{"responses": map[string]any{"exists": true}}
	if rt, err := mockRelation(&nodemock.Config{Relation: " False "}, ruleObj, "[responses.exists] == true", stepMap); err != nil || rt != "False" {
		t.Fatalf("configured relation: %s %v", rt, err)
	}
	if rt, err := mockRelation(&nodemock.Config{}, ruleObj, "[responses.exists] == true", stepMap); err != nil || rt != types.True {
		t.Fatalf("switch condition: %s %v", rt, err)
	}
	if rt, err := mockRelation(&nodemock.Config{}, ruleObj, "", stepMap); err != nil || rt != types.Success {
		t.Fatalf("default: %s %v", rt, err)
	}
	if _, err := mockRelation(&nodemock.Config{}, ruleObj, "[responses.exists] ==", stepMap); err == nil {
		t.Fatal("want condition error")
	}
}
