package commnode

import (
	"strings"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/logs"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
)

// 条件判断节点的返回值定义：switch_condition 为空 / 不为空时都要按 responses 求值并写入本节点返回值
const condSwitchRespTestDSL = `{
  "ruleChain": {"id": "R000003", "name": "cond_resp"},
  "metadata": {
    "nodes": [
      {"id": "N000103__c", "type": "custom/CondSwitch", "name": "条件判断",
       "configuration": {
         "node_config": {"switch_condition": "SWITCH_CONDITION"},
         "arguments": [{"key": "a", "value": "", "type": "int64", "policy": "frontend"}],
         "responses": [
           {"key": "double", "type": "formula", "source": "value", "value": "[arguments.a] * 2"},
           {"key": "fixed", "type": "string", "source": "value", "value": "ok"}
         ]
       }}
    ],
    "connections": []
  }
}`

func runCondSwitchResp(t *testing.T, switchCondition string, input map[string]any) (string, map[string]any) {
	t.Helper()
	if engine.MysqlLogger == nil {
		engine.MysqlLogger = logs.NewPrintLogger(logs.INFO)
	}
	dsl := strings.Replace(condSwitchRespTestDSL, "SWITCH_CONDITION", switchCondition, 1)
	ruleEngine, err := rulego.New("cond_switch_resp", []byte(dsl))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	defer rulego.Del("cond_switch_resp")

	flowCtx := paramx.NewFlowContext("R000003", "inst", input, func(string, any) (any, bool) { return nil, false })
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
		if err != nil {
			t.Logf("err=%v", err)
		}
		close(done)
	}))
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout")
	}
	out := new(paramx.FlowContext)
	_ = conv.Unmarshal(data, out)
	resp, ok := out.GetStepResponse("N000103__c")
	if !ok {
		// 走 Failure 时消息体不带本节点 step，只返回路由结果
		return relation, nil
	}
	respMap := make(map[string]any)
	_ = conv.Unmarshal(conv.String(resp), &respMap)
	return relation, respMap
}

func TestCondSwitchNode_ResponsesWithoutCondition(t *testing.T) {
	_, resp := runCondSwitchResp(t, "", map[string]any{"a": 21})
	if conv.String(resp["double"]) != "42" || conv.String(resp["fixed"]) != "ok" {
		t.Fatalf("responses without condition: %v", resp)
	}
}

func TestCondSwitchNode_ResponsesUsedByCondition(t *testing.T) {
	relation, resp := runCondSwitchResp(t, "[responses.double] > 40", map[string]any{"a": 21})
	if relation != "True" || conv.String(resp["double"]) != "42" {
		t.Fatalf("condition on responses: relation=%s resp=%v", relation, resp)
	}
	relation, _ = runCondSwitchResp(t, "[responses.double] > 40", map[string]any{"a": 1})
	if relation != "False" {
		t.Fatalf("condition on responses: relation=%s", relation)
	}
}

func TestCondSwitchNode_NoConditionGoesSuccess(t *testing.T) {
	relation, _ := runCondSwitchResp(t, "", map[string]any{"a": 21})
	if relation != types.Success {
		t.Fatalf("no condition should route Success, got relation=%s", relation)
	}
}

func TestCondSwitchNode_ConditionErrorGoesFailure(t *testing.T) {
	relation, _ := runCondSwitchResp(t, "[arguments.a] >> > (", map[string]any{"a": 21})
	if relation != types.Failure {
		t.Fatalf("condition error should route Failure, got relation=%s", relation)
	}
}

// 节点日志 result：配置了返回值时记录返回值（条件结果已体现在分支上），未配置返回值时记录条件判断结果
func TestCondSwitchLogResult(t *testing.T) {
	resp := map[string]any{"retire_months": 286}
	if got := condSwitchLogResult(resp, false); conv.String(got) != conv.String(resp) {
		t.Fatalf("with responses should log responses, got %v", got)
	}
	if got := condSwitchLogResult(nil, false); got != false {
		t.Fatalf("without responses should log condition result, got %v", got)
	}
	if got := condSwitchLogResult(map[string]any{}, true); got != true {
		t.Fatalf("empty responses should log condition result, got %v", got)
	}
}
