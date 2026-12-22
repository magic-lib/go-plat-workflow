package commnode

import (
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
)

const paramInputTestDSL = `{
  "ruleChain": {"id": "R000001", "name": "input"},
  "metadata": {
    "nodes": [
      {"id": "N000010__in", "type": "custom/ParamInput", "name": "参数输入",
       "configuration": {
         "input_params": [{"key": "uid", "type": "int64"}, {"key": "flag", "type": "bool"}, {"key": "phone", "type": "string"},
           {"key": "unset", "type": "string"}, {"key": "level", "type": "int64", "value": "3"},
           {"key": "src", "value": "{{arguments.channel}}"}, {"key": "score", "type": "int64", "value": "100"}, {"key": "raw"}],
         "arguments": [
           {"key": "uid", "value": "{{arguments.uid}}", "type": "int64"},
           {"key": "flag", "value": "true", "type": "bool"},
           {"key": "phone", "value": "{{arguments.N000010__in.phone}}", "type": "string"},
           {"key": "score", "value": "{{arguments.score}}", "type": "int64"},
           {"key": "raw", "value": "{{arguments.uid}}"}
         ]}}
    ],
    "connections": []
  }
}`

func TestParamInputNode_OnMsg(t *testing.T) {
	ruleEngine, err := rulego.New("param_input_ok", []byte(paramInputTestDSL))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	defer rulego.Del("param_input_ok")

	flowCtx := paramx.NewFlowContext("R000001", "inst", map[string]any{"uid": "7", "channel": "web", "N000010__in": map[string]any{"phone": "138"}},
		func(key string, val any) (any, bool) { return val, key == "N000010__in" })
	md := types.NewMetadata()
	md.PutValue("project", "p1")
	md.PutValue("env", "test")
	msg := types.NewMsg(0, "TEST", types.JSON, md, conv.String(flowCtx))

	var (
		relation string
		data     string
	)
	done := make(chan struct{})
	ruleEngine.OnMsg(msg, types.WithOnEnd(func(ctx types.RuleContext, m types.RuleMsg, err error, relationType string) {
		relation, data = relationType, m.GetData()
		close(done)
	}))
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout")
	}
	if relation != types.Success {
		t.Fatalf("relation=%s", relation)
	}
	out := new(paramx.FlowContext)
	_ = conv.Unmarshal(data, out)
	step := out.GetStep("N000010__in")
	if step == nil || step.Status != paramx.StepStatusSuccess {
		t.Fatalf("unexpected step: %+v", step)
	}
	// 没传的 unset：arguments 为 null 表示没传，responses 按 string 类型补零值
	resp := conv.String(step.Responses)
	if resp != `{"flag":true,"level":3,"phone":"138","raw":"7","score":100,"src":"web","uid":7,"unset":""}` {
		t.Fatalf("unexpected responses: %s", resp)
	}
	args := conv.String(step.Arguments)
	if args != `{"flag":true,"level":3,"phone":"138","raw":"7","score":100,"src":"web","uid":7,"unset":null}` {
		t.Fatalf("unexpected arguments: %s", args)
	}
}

// 来源取不到值且没有默认值（或默认值也取不到）时：arguments 为 nil 表示没传，responses 按类型补零值，
// 未配置类型和 formula 仍为 nil
func TestParamInputNode_ZeroFilledResponses(t *testing.T) {
	x := (&ParamInputNode{}).New().(*ParamInputNode)
	x.Configuration.InputParams = []*ParamInputParam{
		{Key: "s", Type: "string"}, {Key: "b", Type: "bool"}, {Key: "n", Type: "int64"},
		{Key: "f", Type: "float64"}, {Key: "list", Type: "slice"}, {Key: "m", Type: "map"}, {Key: "raw"}, {Key: "fx", Type: "formula"},
		{Key: "d", Type: "int64", Value: "{{arguments.missing}}"},
	}
	values := x.collectValues(map[string]any{}, map[string]any{})
	if got := conv.String(values); got != `{"b":null,"d":null,"f":null,"fx":null,"list":null,"m":null,"n":null,"raw":null,"s":null}` {
		t.Fatalf("arguments = %s", got)
	}
	responses := x.zeroFilledResponses(values)
	if got := conv.String(responses); got != `{"b":false,"d":0,"f":0,"fx":null,"list":[],"m":{},"n":0,"raw":null,"s":""}` {
		t.Fatalf("responses = %s", got)
	}
	if values["s"] != nil {
		t.Fatalf("filling responses should not change arguments: %v", values["s"])
	}
}
