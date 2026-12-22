package workflow

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestActivityParamOptions(t *testing.T) {
	got := ActivityParamOptions(json.RawMessage(`[{"key":"id","type":"int64"},{"key":"remark","options":[" A ","B","A","",null]},{"key":"n","options":[1,2]}]`))
	want := map[string][]string{"remark": {"A", "B"}, "n": {"1", "2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, raw := range []string{``, `null`, `{bad`, `[]`, `[{"key":"a"}]`} {
		if got := ActivityParamOptions(json.RawMessage(raw)); got != nil {
			t.Errorf("%q: got %v, want nil", raw, got)
		}
	}
	// 历史数据以字符串形式存放的数组
	if got := ActivityParamOptions(json.RawMessage(`"[{\"key\":\"a\",\"options\":[\"x\"]}]"`)); !reflect.DeepEqual(got, map[string][]string{"a": {"x"}}) {
		t.Errorf("string-encoded: %v", got)
	}
}

func TestResolveParamOptions(t *testing.T) {
	acts := map[string]map[string][]string{
		ActivityOptionKey("ns", "A"): {"remark": {"x", "y", "z"}},
		ActivityOptionKey("ns", "B"): {"note": {"z", "y"}},
		ActivityOptionKey("ns", "C"): {"note": {"none"}},
	}
	node := func(activities string) *NodeDef {
		return &NodeDef{Configuration: json.RawMessage(`{"node_config":{"activities":` + activities + `}}`)}
	}
	cases := []struct {
		name string
		acts string
		want map[string][]string
	}{
		{"节点参数名可与 Activity 参数名不同", `[[{"act_namespace":"ns","act_name":"A","arguments":[{"key":"remark","source":"ref_node","ref":"{{arguments.msg}}"}]}]]`, map[string][]string{"msg": {"x", "y", "z"}}},
		{"没有 ref 时看 value，兼容旧写法", `[[{"act_namespace":"ns","act_name":"A","arguments":[{"key":"remark","value":"{{msg}}"}]}]]`, map[string][]string{"msg": {"x", "y", "z"}}},
		{"多个 Activity 引用同一参数取交集", `[[{"act_namespace":"ns","act_name":"A","arguments":[{"key":"remark","ref":"{{arguments.msg}}"}]}],[{"act_namespace":"ns","act_name":"B","arguments":[{"key":"note","ref":"{{arguments.msg}}"}]}]]`, map[string][]string{"msg": {"y", "z"}}},
		{"交集为空不限制", `[[{"act_namespace":"ns","act_name":"A","arguments":[{"key":"remark","ref":"{{arguments.msg}}"}]},{"act_namespace":"ns","act_name":"C","arguments":[{"key":"note","ref":"{{arguments.msg}}"}]}]]`, nil},
		{"固定值与引用前序不继承", `[[{"act_namespace":"ns","act_name":"A","arguments":[{"key":"remark","source":"value","value":"x"},{"key":"remark","ref":"{{steps.a.responses.msg}}"}]}]]`, nil},
		{"arguments 不是数组", `[[{"act_namespace":"ns","act_name":"A","arguments":{"remark":"{{arguments.msg}}"}}]]`, nil},
	}
	for _, c := range cases {
		if got := node(c.acts).ResolveParamOptions(acts); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFindParamOptionViolations(t *testing.T) {
	options := map[string]map[string][]string{"N1": {"remark": {"A", "B"}}}
	overrides := map[string]map[string]any{
		"N1__ok":     {"remark": map[string]any{"src": "fixed", "value": "A"}, "id": map[string]any{"src": "fixed", "value": "9"}},
		"N1__bad":    {"remark": map[string]any{"src": "fixed", "value": "a"}},
		"N1__old":    {"remark": map[string]any{"src": "fixed", "value": "legacy"}},
		"N1__plain":  {"remark": "C"},
		"N1__empty":  {"remark": map[string]any{"src": "fixed", "value": ""}},
		"N1__ref":    {"remark": map[string]any{"src": "upstream", "value": "{{steps.x.responses.r}}"}},
		"N1__entry":  {"remark": map[string]any{"src": "entry", "value": "{{arguments.remark}}"}},
		"N1__remove": {"remark": map[string]any{"src": "fixed", "value": "gone"}},
		"N2__x":      {"remark": map[string]any{"src": "fixed", "value": "free"}},
	}
	ids := []string{"N1__ok", "N1__bad", "N1__old", "N1__plain", "N1__empty", "N1__ref", "N1__entry", "N2__x"}
	got := FindParamOptionViolations(ids, overrides, options)
	want := []ParamOptionViolation{{"N1__bad", "remark", "a"}, {"N1__old", "remark", "legacy"}, {"N1__plain", "remark", "C"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// 上次保存就有的旧值放行；复制实例后沿用同一旧值也放行（只比较节点定义，不比较实例）
	left := ExcludeSavedViolations(got, `{"N1__other":{"remark":{"src":"fixed","value":"legacy"}},"N2__x":{"remark":{"src":"fixed","value":"a"}}}`)
	if want := []ParamOptionViolation{want[0], want[2]}; !reflect.DeepEqual(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
	if left := ExcludeSavedViolations(got, ""); len(left) != 3 {
		t.Fatalf("no saved overrides: %v", left)
	}

	err := ParamOptionViolationError(left)
	if !errors.Is(err, ErrParamValueNotInOptions) || !strings.Contains(err.Error(), "N1__bad") {
		t.Fatalf("err=%v", err)
	}
	if err := ParamOptionViolationError(nil); err != nil {
		t.Fatalf("err=%v, want nil", err)
	}
}
