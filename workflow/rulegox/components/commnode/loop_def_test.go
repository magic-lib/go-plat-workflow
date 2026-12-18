package commnode

import (
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
	"github.com/rulego/rulego/api/types"
)

// loopDefResultOf 取节点定义方式循环节点的输出 result 与执行统计。
func loopDefResultOf(t *testing.T, out *paramx.FlowContext) (any, map[string]any) {
	t.Helper()
	step := out.GetStep("N000020__loop")
	if step == nil {
		t.Fatalf("loop step missing")
	}
	resp, ok := step.Responses.(map[string]any)
	if !ok {
		t.Fatalf("unexpected responses: %s", conv.String(step.Responses))
	}
	if len(resp) != 1 {
		t.Fatalf("responses should only have result: %s", conv.String(resp))
	}
	stats, _ := step.Arguments["loop_stats"].(map[string]any)
	return resp["result"], stats
}

func TestLoopNodeDef_SliceWithSchemaAndMapping(t *testing.T) {
	cfg := `{"items_type":"slice","body_id":"S000001",
		"item_schema":[{"key":"id","type":"string","required":true},{"key":"age","type":"int64"}],
		"arg_mapping":[{"key":"uid","value":"{{arguments._loop.item.id}}"}]}`
	args := `[{"key":"loop_items","value":"[{\"id\":1,\"age\":\"20\"},{\"id\":2,\"age\":\"30\"}]","type":"slice"}]`
	// 外层的 uid 不应传进子链：子链只拿到映射的参数
	relation, out, err := runLoopChain(t, "loop_def_slice", cfg, args, map[string]any{"uid": "outer"})
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	result, stats := loopDefResultOf(t, out)
	list, ok := result.([]any)
	if !ok || len(list) != 2 {
		t.Fatalf("result should be slice of 2: %s", conv.String(result))
	}
	for i, want := range []struct{ uid, age string }{{"1", "20"}, {"2", "30"}} {
		m, _ := list[i].(map[string]any)
		item, _ := m["item"].(map[string]any)
		if conv.String(m["uid"]) != want.uid || conv.String(item["id"]) != want.uid || conv.String(item["age"]) != want.age {
			t.Fatalf("result[%d]: %s", i, conv.String(list[i]))
		}
	}
	if conv.String(stats["success"]) != "2" || conv.String(stats["failed"]) != "0" {
		t.Fatalf("stats: %s", conv.String(stats))
	}
}

func TestLoopNodeDef_ObjectResultKeyed(t *testing.T) {
	cfg := `{"items_type":"object","body_type":"subchain","body_id":"S000001",
		"arg_mapping":[{"key":"uid","value":"{{arguments._loop.key}}"}]}`
	args := `[{"key":"loop_items","value":"{{steps.N000001__src.responses.obj}}","type":"map"}]`
	_, out, err := runLoopChain(t, "loop_def_object", cfg, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := loopDefResultOf(t, out)
	m, ok := result.(map[string]any)
	if !ok || len(m) != 2 {
		t.Fatalf("result should be object of 2: %s", conv.String(result))
	}
	for k, want := range map[string]string{"x": "1", "y": "2"} {
		r, _ := m[k].(map[string]any)
		if conv.String(r["item"]) != want || conv.String(r["uid"]) != k {
			t.Fatalf("result[%s]: %s", k, conv.String(m[k]))
		}
	}
}

func TestLoopNodeDef_NoMappingScoped(t *testing.T) {
	cfg := `{"items_type":"slice","body_id":"S000001"}`
	args := `[{"key":"loop_items","value":"[\"a\"]","type":"slice"}]`
	_, out, err := runLoopChain(t, "loop_def_scoped", cfg, args, map[string]any{"uid": 7})
	if err != nil {
		t.Fatal(err)
	}
	result, _ := loopDefResultOf(t, out)
	list, _ := result.([]any)
	if len(list) != 1 {
		t.Fatalf("result: %s", conv.String(result))
	}
	m, _ := list[0].(map[string]any)
	if m["uid"] != nil || conv.String(m["item"]) != "a" {
		t.Fatalf("outer argument leaked into sub chain: %s", conv.String(m))
	}
}

func TestLoopNodeDef_ItemsTypeMismatch(t *testing.T) {
	cfg := `{"items_type":"object","body_id":"S000001"}`
	args := `[{"key":"loop_items","value":"{{steps.N000001__src.responses.list}}","type":"map"}]`
	relation, _, err := runLoopChain(t, "loop_def_mismatch", cfg, args, nil)
	if relation != types.Failure || err == nil || !strings.Contains(err.Error(), "loop_items 应为 object") {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
}

func TestLoopNodeDef_ContinueKeepsPositions(t *testing.T) {
	cfg := `{"items_type":"slice","body_id":"S000001","fail_policy":"continue",
		"item_schema":[{"key":"id","type":"int64","required":true}]}`
	args := `[{"key":"loop_items","value":"[{\"id\":1},{},{\"id\":\"x\"},{\"id\":3}]","type":"slice"}]`
	relation, out, err := runLoopChain(t, "loop_def_continue", cfg, args, nil)
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	result, stats := loopDefResultOf(t, out)
	list, _ := result.([]any)
	if len(list) != 4 || list[0] == nil || list[1] != nil || list[2] != nil || list[3] == nil {
		t.Fatalf("result: %s", conv.String(result))
	}
	errs := conv.String(stats["errors"])
	if conv.String(stats["failed"]) != "2" || !strings.Contains(errs, "缺少必填属性 id") || !strings.Contains(errs, "属性 id") {
		t.Fatalf("stats: %s", conv.String(stats))
	}
}

func TestLoopNodeDef_StopFillsNull(t *testing.T) {
	cfg := `{"items_type":"slice","body_id":"S000001"}`
	args := `[{"key":"loop_items","value":"[\"a\",\"bad\",\"c\"]","type":"slice"}]`
	relation, out, err := runLoopChain(t, "loop_def_stop", cfg, args, nil)
	if relation != types.Failure || err == nil {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	result, _ := loopDefResultOf(t, out)
	list, _ := result.([]any)
	if len(list) != 3 || list[0] == nil || list[1] != nil || list[2] != nil {
		t.Fatalf("result: %s", conv.String(result))
	}
}

func TestLoopConfigNormalizeDef(t *testing.T) {
	cases := []struct {
		cfg     LoopConfig
		wantErr string
	}{
		{LoopConfig{ItemsType: "slice", BodyID: "S1", Range: "[1]"}, ""},
		{LoopConfig{ItemsType: "list", BodyID: "S1", Range: "[1]"}, "循环数据类型只能是"},
		{LoopConfig{ItemsType: "slice", Mode: LoopModeWhile, Condition: "true", BodyID: "S1"}, "只支持遍历"},
		{LoopConfig{ItemsType: "slice", BodyType: "rootchain", BodyID: "R1", Range: "[1]"}, "循环体只能是子链"},
		{LoopConfig{ItemsType: "slice", BodyID: "S1", Range: "[1]", ItemSchema: []LoopItemField{{Key: "a"}, {Key: "a"}}}, "重复"},
		{LoopConfig{ItemsType: "slice", BodyID: "S1", Range: "[1]", ArgMapping: []LoopArgMapping{{Key: "", Value: "x"}}}, "参数名不能为空"},
		{LoopConfig{ItemsType: "object", BodyID: "S1"}, "loop_items"},
	}
	for i, c := range cases {
		cfg := c.cfg
		err := cfg.normalize()
		if c.wantErr == "" {
			if err != nil || cfg.Mode != LoopModeForeach || cfg.BodyType != "subchain" {
				t.Fatalf("case %d: err=%v cfg=%+v", i, err, cfg)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Fatalf("case %d: want %q, got %v", i, c.wantErr, err)
		}
	}
}

func TestConvertLoopField(t *testing.T) {
	if v, err := convertLoopField("int64", "12"); err != nil || conv.String(v) != "12" {
		t.Fatalf("int64: %v %v", v, err)
	}
	if v, err := convertLoopField("slice", `[1,2]`); err != nil || len(v.([]any)) != 2 {
		t.Fatalf("slice: %v %v", v, err)
	}
	if _, err := convertLoopField("map", `[1]`); err == nil {
		t.Fatalf("map from array should fail")
	}
	if _, err := convertLoopField("bool", "maybe"); err == nil {
		t.Fatalf("bool from maybe should fail")
	}
}

func TestLoopNodeDef_UnlimitedIterations(t *testing.T) {
	// 最大循环次数 -1：不限制，遍历完全部数据（这里数据条数多于默认上限 100）
	items := make([]string, 120)
	for i := range items {
		items[i] = `\"v\"`
	}
	cfg := `{"items_type":"slice","body_id":"S000001","max_iterations":-1,"concurrency":10}`
	args := `[{"key":"loop_items","value":"[` + strings.Join(items, ",") + `]","type":"slice"}]`
	relation, out, err := runLoopChain(t, "loop_def_unlimited", cfg, args, nil)
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	result, stats := loopDefResultOf(t, out)
	if list, _ := result.([]any); len(list) != 120 || conv.String(stats["success"]) != "120" {
		t.Fatalf("len=%d stats=%s", len(list), conv.String(stats))
	}
}

func TestLoopConfigNormalize_MaxIterations(t *testing.T) {
	cases := []struct {
		cfg     LoopConfig
		want    int
		wantErr string
	}{
		{LoopConfig{Range: "[1]", BodyType: "subchain", BodyID: "S1", MaxIterations: -1}, -1, ""},
		{LoopConfig{Range: "[1]", BodyType: "subchain", BodyID: "S1"}, DefaultLoopMaxIterations, ""},
		{LoopConfig{Range: "[1]", BodyType: "subchain", BodyID: "S1", MaxIterations: -2}, 0, "-1（不限制）或正整数"},
		{LoopConfig{Mode: LoopModeWhile, Condition: "true", BodyType: "subchain", BodyID: "S1", MaxIterations: -1}, 0, "条件循环必须设置最大循环次数"},
		{LoopConfig{Range: "[1]", BodyType: "subchain", BodyID: "S1", MaxIterations: 1001}, 0, "不能超过"},
	}
	for i, c := range cases {
		cfg := c.cfg
		err := cfg.normalize()
		if c.wantErr == "" {
			if err != nil || cfg.MaxIterations != c.want {
				t.Fatalf("case %d: err=%v max=%d", i, err, cfg.MaxIterations)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Fatalf("case %d: want %q, got %v", i, c.wantErr, err)
		}
	}
}

func TestLoopNodeDef_BreakCondition(t *testing.T) {
	// 提前结束：第 2 项的返回值满足结束条件，第 3 项不执行，result 对应位置为 null
	cfg := `{"items_type":"slice","body_id":"S000001","break_condition":"[arguments._loop.last.item] == \"b\""}`
	args := `[{"key":"loop_items","value":"[\"a\",\"b\",\"c\"]","type":"slice"}]`
	relation, out, err := runLoopChain(t, "loop_def_break", cfg, args, nil)
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	result, stats := loopDefResultOf(t, out)
	list, _ := result.([]any)
	if len(list) != 3 || list[0] == nil || list[1] == nil || list[2] != nil {
		t.Fatalf("result: %s", conv.String(result))
	}
	if conv.String(stats["break_index"]) != "1" || conv.String(stats["count"]) != "2" {
		t.Fatalf("stats: %s", conv.String(stats))
	}
}

// 循环节点的入参里要记下这次实际循环的数据 loop_items，日志和流程视图才看得到
func TestLoopNodeDef_StepArgumentsHaveLoopItems(t *testing.T) {
	cfg := `{"items_type":"slice","body_id":"S000001"}`
	args := `[{"key":"loop_items","value":"{{arguments.list}}","type":"slice"}]`
	relation, out, err := runLoopChain(t, "loop_def_args", cfg, args, map[string]any{"list": []any{"a", "b"}})
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	step := out.GetStep("N000020__loop")
	if step == nil {
		t.Fatalf("loop step missing")
	}
	got, ok := step.Arguments["loop_items"].([]any)
	if !ok || len(got) != 2 || conv.String(got[0]) != "a" || conv.String(got[1]) != "b" {
		t.Fatalf("loop_items in step arguments: %s", conv.String(step.Arguments))
	}
}

// 节点定义方式每一轮执行的子链不写节点日志，整个循环只由循环节点记一条
func TestLoopNodeDef_IterationNodeLogOff(t *testing.T) {
	cfg := `{"items_type":"slice","body_id":"S000001"}`
	args := `[{"key":"loop_items","value":"{{steps.N000001__src.responses.list}}","type":"slice"}]`
	relation, out, err := runLoopChain(t, "loop_def_logoff", cfg, args, nil)
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	result, _ := loopDefResultOf(t, out)
	list, ok := result.([]any)
	if !ok || len(list) != 3 {
		t.Fatalf("result: %s", conv.String(result))
	}
	for i, v := range list {
		m, _ := v.(map[string]any)
		if conv.String(m["node_log_off"]) != "1" {
			t.Fatalf("iteration %d should turn node log off: %s", i, conv.String(v))
		}
	}
	// 关闭节点日志时直接返回，不连 Redis
	cli, pushErr := pushNodeLog(nil, &rulegox.ActivityMetaData{Project: "p1", NodeLogOff: "1"}, "span", 0, "N1", "n", "success", "info", types.Success, nil, nil, nil, nil)
	if cli != nil || pushErr != nil {
		t.Fatalf("node log off should skip push: cli=%v err=%v", cli, pushErr)
	}
}

// 调用方把 loop_items 作为 JSON 字符串传入时，按 items_type 解析成数组 / 对象记进入参，每一项也是解析后的值
func TestLoopNodeDef_LoopItemsStringParsed(t *testing.T) {
	args := `[{"key":"loop_items","value":"{{arguments.list}}","type":"slice"}]`
	relation, out, err := runLoopChain(t, "loop_def_str_slice", `{"items_type":"slice","body_id":"S000001"}`, args,
		map[string]any{"list": `[{"phone":"1"},{"phone":"2"}]`})
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	step := out.GetStep("N000020__loop")
	got, ok := step.Arguments["loop_items"].([]any)
	if !ok || len(got) != 2 {
		t.Fatalf("loop_items should be parsed slice: %s", conv.String(step.Arguments["loop_items"]))
	}
	result, _ := loopDefResultOf(t, out)
	list, _ := result.([]any)
	if len(list) != 2 {
		t.Fatalf("result: %s", conv.String(result))
	}
	first, _ := list[0].(map[string]any)
	if item, ok := first["item"].(map[string]any); !ok || conv.String(item["phone"]) != "1" {
		t.Fatalf("item should be object: %s", conv.String(list[0]))
	}

	relation, out, err = runLoopChain(t, "loop_def_str_obj", `{"items_type":"object","body_id":"S000001"}`, args,
		map[string]any{"list": `{"a":1,"b":2}`})
	if err != nil || relation != types.Success {
		t.Fatalf("relation=%s err=%v", relation, err)
	}
	if m, ok := out.GetStep("N000020__loop").Arguments["loop_items"].(map[string]any); !ok || len(m) != 2 {
		t.Fatalf("loop_items should be parsed object: %s", conv.String(out.GetStep("N000020__loop").Arguments["loop_items"]))
	}
}

func TestParseLoopItemsValue(t *testing.T) {
	cases := []struct {
		in        any
		itemsType string
		want      string
	}{
		{nil, LoopItemsSlice, `[]`},
		{"", LoopItemsObject, `{}`},
		{"null", LoopItemsSlice, `[]`},
		{` [1,2] `, LoopItemsSlice, `[1,2]`},
		{`{"a":1}`, LoopItemsObject, `{"a":1}`},
		{[]map[string]any{{"a": 1}}, LoopItemsSlice, `[{"a":1}]`},
		{"abc", LoopItemsSlice, `abc`},
	}
	for _, c := range cases {
		if got := conv.String(parseLoopItemsValue(c.in, c.itemsType)); got != c.want {
			t.Fatalf("parseLoopItemsValue(%v, %s)=%s want %s", c.in, c.itemsType, got, c.want)
		}
	}
}
