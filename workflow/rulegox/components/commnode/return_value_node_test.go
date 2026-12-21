package commnode

import (
	"fmt"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-utils/utils/httputil/param"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
)

// 链返回值定义 7 个字段，返回值节点只配置了 is_blocked，其余字段应按类型零值补齐
const returnValueZeroFillDSL = `{
  "ruleChain": {"id": "R000002", "name": "return_zero", "root": true,
    "additionalInfo": {"root_responses": [
      {"key": "is_blocked", "type": "bool"},
      {"key": "block_reason", "type": "string"},
      {"key": "score", "type": "int64"},
      {"key": "rate", "type": "float64"},
      {"key": "tags", "type": "slice"},
      {"key": "extra", "type": "map"},
      {"key": "raw"},
      {"key": "expr", "type": "formula"}
    ]}},
  "metadata": {
    "nodes": [
      {"id": "N000065__rv", "type": "custom/ReturnValue", "name": "不拦截",
       "configuration": {"arguments": [{"key": "is_blocked", "type": "bool", "value": "true"}]}}
    ],
    "connections": []
  }
}`

// 返回值节点未配置任何参数时，也按链返回值定义补齐
const returnValueNoArgsDSL = `{
  "ruleChain": {"id": "R000003", "name": "return_no_args", "root": true,
    "additionalInfo": {"root_responses": [{"key": "is_blocked", "type": "bool"}, {"key": "block_reason", "type": "string"}]}},
  "metadata": {
    "nodes": [{"id": "N000065__rv", "type": "custom/ReturnValue", "name": "空返回", "configuration": {}}],
    "connections": []
  }
}`

// 链没有返回值定义时保持原行为：只返回节点配置的字段
const returnValueNoDefsDSL = `{
  "ruleChain": {"id": "R000004", "name": "return_no_defs", "root": true},
  "metadata": {
    "nodes": [
      {"id": "N000065__rv", "type": "custom/ReturnValue", "name": "返回",
       "configuration": {"arguments": [{"key": "is_blocked", "type": "bool", "value": "false"}]}}
    ],
    "connections": []
  }
}`

func runReturnValueChain(t *testing.T, id, dsl string) string {
	t.Helper()
	ruleEngine, err := rulego.New(id, []byte(dsl))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	defer rulego.Del(id)

	flowCtx := paramx.NewFlowContext("R", "inst", map[string]any{}, nil)
	md := types.NewMetadata()
	md.PutValue("project", "p1")
	md.PutValue("env", "test")
	var (
		relation string
		data     string
	)
	done := make(chan struct{})
	ruleEngine.OnMsg(types.NewMsg(0, "TEST", types.JSON, md, conv.String(flowCtx)), types.WithOnEnd(func(ctx types.RuleContext, m types.RuleMsg, err error, relationType string) {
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
	return conv.String(out.GetResponses())
}

func TestReturnValueNode_FillMissingWithZeroValue(t *testing.T) {
	cases := []struct {
		name, id, dsl, want string
	}{
		{"部分配置按类型补零值", "return_zero_fill", returnValueZeroFillDSL,
			`{"block_reason":"","expr":null,"extra":{},"is_blocked":true,"rate":0,"raw":null,"score":0,"tags":[]}`},
		{"未配置参数也补齐", "return_zero_no_args", returnValueNoArgsDSL,
			`{"block_reason":"","is_blocked":false}`},
		{"无返回值定义保持原样", "return_zero_no_defs", returnValueNoDefsDSL,
			`{"is_blocked":false}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := runReturnValueChain(t, c.id, c.dsl); got != c.want {
				t.Fatalf("responses=%s, want %s", got, c.want)
			}
		})
	}
}

// 返回值节点日志的参数固定为空对象，不记整条链的调用入参
func TestReturnValueLogArgsEmpty(t *testing.T) {
	if got := conv.String(returnValueLogArgs()); got != "{}" {
		t.Fatalf("return value log args should be empty object, got %s", got)
	}
}

// formula 参数的计算结果按链返回值定义的类型转换；非 formula 参数、定义里没有的 Key、转换失败的值保持不变
func TestConvertFormulaResponses(t *testing.T) {
	defs := []chainResponseDef{
		{Key: "score", Type: "int64"},
		{Key: "rate", Type: "float64"},
		{Key: "flag", Type: "bool"},
		{Key: "name", Type: "string"},
		{Key: "bad", Type: "int64"},
		{Key: "plain", Type: "int64"},
		{Key: "expr", Type: "formula"},
	}
	args := []*param.BindConfig{
		{Key: "score", Type: "formula"},
		{Key: "rate", Type: "formula"},
		{Key: "flag", Type: "formula"},
		{Key: "name", Type: "formula"},
		{Key: "bad", Type: "formula"},
		{Key: "plain", Type: "string"},
		{Key: "expr", Type: "formula"},
		{Key: "undefined", Type: "formula"},
	}
	resolved := map[string]any{
		"score": float64(3), "rate": 2, "flag": "true", "name": 123,
		"bad": "abc", "plain": "5", "expr": 1.5, "undefined": 7,
	}
	convertFormulaResponses(resolved, args, defs)
	want := map[string]string{
		"score": "int64:3", "rate": "float64:2", "flag": "bool:true", "name": "string:123",
		"bad": "string:abc", "plain": "string:5", "expr": "float64:1.5", "undefined": "int:7",
	}
	for k, w := range want {
		if got := fmt.Sprintf("%T:%v", resolved[k], resolved[k]); got != w {
			t.Errorf("%s = %s, want %s", k, got, w)
		}
	}
}
