package commnode

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/conn"
	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/action"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-utils/templates"
	"github.com/magic-lib/go-plat-utils/utils/httputil/param"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
)

// 1. 加法：输入两个数字，返回和
type AddReq struct {
	A int `json:"a"`
	B int `json:"b"`
}

func TestCreateNodeResponse(t *testing.T) {
	allDataMap := map[string]any{
		"steps": map[string]any{
			"A000013__iooum": map[string]any{
				"responses": []any{1},
			},
			"A000014__no3m7": map[string]any{
				"responses": []any{"N60", "ZAMTEL", "AIRTEL DATA"},
			},
		},
	}
	responseList := []*param.BindConfig{
		{Key: "result", Value: "In(5, {{steps.A000013__iooum.responses}}) || (In(3, {{steps.A000013__iooum.responses}}) && (In('N60', {{steps.A000014__no3m7.responses}}) || In('ZAMTEL', {{steps.A000014__no3m7.responses}})))", Type: "formula"},
	}
	ruleObj := templates.NewRuleExprEngine()

	dataMap := GetActivityParam(ruleObj, allDataMap, responseList)
	if len(dataMap) == 0 {
		// 如果没有定义，就将所有activity的返回值进行合并输出
		//newDataMap := make(map[string]any)
		//for _, oneStep := range stepFlowCtx.Steps {
		//	if cond.IsJsonMap(conv.String(oneStep.Responses)) {
		//		newDataMap2 := make(map[string]any)
		//		_ = conv.Unmarshal(conv.String(oneStep.Responses), &newDataMap2)
		//		for k, v := range newDataMap2 {
		//			newDataMap[k] = v
		//		}
		//	}
		//}
		//fmt.Println("newDataMap", newDataMap)
	} else {
		fmt.Println("dataMap", dataMap)
	}
}
func AddMethod(_ context.Context, req *AddReq) (int, error) {
	fmt.Println("[AddMethod] received:", conv.String(req))
	return req.A + req.B, nil
}

// 2. 拼接字符串：输入两个字符串，返回拼接结果
type ConcatReq struct {
	S1 string `json:"s1"`
	S2 string `json:"s2"`
}

func ConcatMethod(_ context.Context, req *ConcatReq) (string, error) {
	fmt.Println("[ConcatMethod] received:", conv.String(req))
	return req.S1 + req.S2, nil
}

var registerTestActionsOnce sync.Once

// runActivityChain 在本地（env 为空，不走 MQ）执行一条由 custom/Activity 节点组成的规则链，返回结束时的流程上下文。
func runActivityChain(t *testing.T, chainID, dsl string, arguments map[string]any) *paramx.FlowContext {
	t.Helper()
	registerTestActionsOnce.Do(func() {
		if err := action.RegisterActor[*AddReq, int](AddMethod, &action.ActMetaData{Namespace: "test", Action: "add"}); err != nil {
			t.Fatalf("register add: %v", err)
		}
		if err := action.RegisterActor[*ConcatReq, string](ConcatMethod, &action.ActMetaData{Namespace: "test", Action: "concat"}); err != nil {
			t.Fatalf("register concat: %v", err)
		}
	})
	prevSaver := defaultNodeLogSaver
	saver := &captureNodeLogSaver{}
	SetNodeLogSaver(saver)
	defer SetNodeLogSaver(prevSaver)

	// 执行 Activity 前要先取到 worker；放一个空 worker 占位，避免连 Redis（env 为空时不会真正用到它）
	const project = "activity_node_test"
	redisCfg := &conn.Connect{Driver: "redis", Host: "127.0.0.1", Port: "1"}
	engine.SetEnvRedisConfig(project, "", redisCfg)
	if _, err := GetMQWorker(project, "", redisCfg, func(string, string, *conn.Connect) (*rulegox.MQWorker, error) {
		return &rulegox.MQWorker{}, nil
	}); err != nil {
		t.Fatalf("cache placeholder worker: %v", err)
	}
	defer func() {
		defaultMQWorkerManager.mu.Lock()
		defer defaultMQWorkerManager.mu.Unlock()
		delete(defaultMQWorkerManager.workers, mqWorkerKey{project: project, redis: redisConnKey(redisCfg)})
	}()

	ruleEngine, err := rulego.New(chainID, []byte(dsl))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	defer rulego.Del(chainID)

	md := types.NewMetadata()
	md.PutValue("project", project)
	flowCtx := paramx.NewFlowContext(chainID, "inst", arguments, func(_ string, val any) (any, bool) { return val, false })
	var (
		data, relation string
		endErr         error
	)
	ruleEngine.OnMsgAndWait(types.NewMsg(0, "TEST", types.JSON, md, conv.String(flowCtx)),
		types.WithOnEnd(func(_ types.RuleContext, m types.RuleMsg, err error, relationType string) {
			data, relation, endErr = m.GetData(), relationType, err
		}))
	if endErr != nil || relation != types.Success {
		t.Fatalf("relation = %s, err = %v, data = %s", relation, endErr, data)
	}
	out := new(paramx.FlowContext)
	if err := conv.Unmarshal(data, out); err != nil {
		t.Fatalf("unmarshal flow context: %v", err)
	}
	// 节点日志是异步写的，每个节点一条，等写完再还原全局 saver
	for deadline := time.Now().Add(5 * time.Second); len(saver.byNodeAndPath()) < len(out.Steps); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("node logs = %v, want %d", saver.byNodeAndPath(), len(out.Steps))
		}
	}
	return out
}

// 本地执行时 Activity 的返回值在 steps.<id>.responses.<id>.responses 下。

// TestRuleGoActivityNode 两个 Activity 节点串联：后一个节点用前一个节点的返回值作为入参。
func TestRuleGoActivityNode(t *testing.T) {
	out := runActivityChain(t, "activity_flow_01", `{
  "ruleChain": {"id": "activity_flow_01", "name": "两个节点串联"},
  "metadata": {
    "nodes": [
      {"id": "n_add", "type": "custom/Activity", "name": "数字相加", "configuration": {
        "arguments": [{"key": "a", "value": "{{arguments.a}}"}, {"key": "b", "value": "{{arguments.b}}"}],
        "node_config": {"activities": [[{"id": "add1", "act_namespace": "test", "act_name": "add",
          "arguments": [{"key": "a", "value": "{{arguments.a}}"}, {"key": "b", "value": "{{arguments.b}}"}]}]]},
        "responses": [{"key": "sum", "value": "{{steps.add1.responses.add1.responses}}", "type": "int64"}]}},
      {"id": "n_concat", "type": "custom/Activity", "name": "字符串拼接", "configuration": {
        "arguments": [{"key": "s1", "value": "{{steps.n_add.responses.sum}}"}],
        "node_config": {"activities": [[{"id": "concat1", "act_namespace": "test", "act_name": "concat",
          "arguments": [{"key": "s1", "value": "{{arguments.s1}}"}, {"key": "s2", "value": "!"}]}]]},
        "responses": [{"key": "text", "value": "{{steps.concat1.responses.concat1.responses}}"}]}}
    ],
    "connections": [{"fromId": "n_add", "toId": "n_concat", "type": "Success"}]
  }
}`, map[string]any{"a": 4, "b": 7})
	if got := conv.String(out.GetStep("n_add").Responses); got != `{"sum":11}` {
		t.Errorf("n_add responses = %s, want sum=11", got)
	}
	if got := conv.String(out.GetStep("n_concat").Responses); got != `{"text":"11!"}` {
		t.Errorf("n_concat responses = %s, want text=11!", got)
	}
}

// TestRuleOneActivityNode 一个节点内按阶段执行两个 Activity：后一阶段用前一阶段的返回值作为入参。
func TestRuleOneActivityNode(t *testing.T) {
	out := runActivityChain(t, "activity_flow_02", `{
  "ruleChain": {"id": "activity_flow_02", "name": "一个节点两个阶段"},
  "metadata": {
    "nodes": [
      {"id": "n_all", "type": "custom/Activity", "name": "相加后拼接", "configuration": {
        "arguments": [{"key": "a", "value": "{{arguments.a}}"}, {"key": "b", "value": "{{arguments.b}}"}],
        "node_config": {"activities": [
          [{"id": "add1", "act_namespace": "test", "act_name": "add",
            "arguments": [{"key": "a", "value": "{{arguments.a}}"}, {"key": "b", "value": "{{arguments.b}}"}]}],
          [{"id": "concat1", "act_namespace": "test", "act_name": "concat",
            "arguments": [{"key": "s1", "value": "{{steps.add1.responses.add1.responses}}"}, {"key": "s2", "value": "!"}]}]
        ]},
        "responses": [{"key": "text", "value": "{{steps.concat1.responses.concat1.responses}}"}]}}
    ],
    "connections": []
  }
}`, map[string]any{"a": 4, "b": 7})
	if got := conv.String(out.GetStep("n_all").Responses); got != `{"text":"11!"}` {
		t.Errorf("n_all responses = %s, want text=11!", got)
	}
}
