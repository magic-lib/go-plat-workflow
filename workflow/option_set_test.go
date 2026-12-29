package workflow

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestOptionSetNormalize(t *testing.T) {
	d := &OptionSetDef{Key: " audit_remark ", Name: " 信审备注 ", Remark: " 说明 ", Options: []string{" A ", "", "B", "A"}}
	if err := d.Normalize(); err != nil {
		t.Fatal(err)
	}
	if d.Key != "audit_remark" || d.Name != "信审备注" || d.Remark != "说明" || !reflect.DeepEqual(d.Options, []string{"A", "B"}) {
		t.Fatalf("got %+v", d)
	}
	for name, bad := range map[string]*OptionSetDef{
		"key 含中文":  {Key: "备注", Name: "n", Options: []string{"A"}},
		"key 数字开头": {Key: "1a", Name: "n", Options: []string{"A"}},
		"没有名称":     {Key: "a", Options: []string{"A"}},
		"备注太长":     {Key: "a", Name: "n", Remark: strings.Repeat("长", 513), Options: []string{"A"}},
		"没有可选值":    {Key: "a", Name: "n", Options: []string{" "}},
	} {
		if err := bad.Normalize(); !errors.Is(err, ErrOptionSetInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestResolveActivityParamOptions(t *testing.T) {
	args := json.RawMessage(`[{"key":"remark","options_ref":"audit_remark","options":["旧副本"]},{"key":"kind","options":["x"]},{"key":"gone","options_ref":"missing","options":["y"]}]`)
	got := ResolveActivityParamOptions(args, map[string][]string{"audit_remark": {"A", "B"}})
	if want := map[string][]string{"remark": {"A", "B"}, "kind": {"x"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got, want := ActivityOptionRefs(args), map[string][]string{"remark": {"audit_remark"}, "gone": {"missing"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %v, want %v", got, want)
	}
}

// 只报因这次修改才失效的值：原本就不在列表里的旧值不报
func TestFindNewlyInvalidValues(t *testing.T) {
	overrides := map[string]map[string]any{
		"N1__a": {"remark": "A"}, "N1__b": {"remark": "B"}, "N1__c": {"remark": "历史值"}, "N1__removed": {"remark": "A"},
	}
	options := func(v ...string) NodeParamOptions {
		return NodeParamOptions{Options: map[string]map[string][]string{"N1": {"remark": v}}}
	}
	got := FindNewlyInvalidValues([]string{"N1__a", "N1__b", "N1__c"}, overrides, options("A", "B"), options("B", "C"))
	if want := []ParamOptionViolation{{InstanceID: "N1__a", Key: "remark", Value: "A"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// 参数引用多组公共可选值：编排里选了组就只能用这组的值
func TestOptionGroups(t *testing.T) {
	args := json.RawMessage(`[{"key":"tags","options_ref":"m6, m7,gone"},{"key":"one","options_ref":"m6,gone"}]`)
	sets := []*OptionSetDef{{Key: "m6", Name: "M6 标签", Options: []string{"K1", "P1"}}, {Key: "m7", Name: "M7 标签", Options: []string{"P1", "P7"}}}
	values := map[string][]string{"m6": {"K1", "P1"}, "m7": {"P1", "P7"}}
	key := ActivityOptionKey("ns", "TAG")
	flat := ResolveActivityParamOptions(args, values)
	if want := map[string][]string{"tags": {"K1", "P1", "P7"}, "one": {"K1", "P1"}}; !reflect.DeepEqual(flat, want) {
		t.Fatalf("合并后 = %v, want %v", flat, want)
	}
	groups := ResolveActivityOptionGroups(args, sets)
	if len(groups) != 1 || len(groups["tags"]) != 2 { // 只剩一组时不分组
		t.Fatalf("groups = %v", groups)
	}

	n := &NodeDef{Configuration: json.RawMessage(`{"node_config":{"activities":[[{"act_namespace":"ns","act_name":"TAG","arguments":[{"key":"tags","ref":"{{arguments.t}}"}]}]]}}`)}
	resolve := func(g map[string][]OptionGroup, flat map[string][]string) NodeParamOptions {
		opts := n.ResolveParamOptions(map[string]map[string][]string{key: flat})
		return NodeParamOptions{
			Options: map[string]map[string][]string{"N1": opts},
			Groups:  map[string]map[string][]OptionGroup{"N1": n.ResolveParamOptionGroups(map[string]map[string][]OptionGroup{key: g}, opts)},
		}
	}
	options := resolve(groups, flat)
	fixed := func(group, value string) map[string]map[string]any {
		return map[string]map[string]any{"N1__a": {"t": map[string]any{"src": "fixed", "type": "slice", "value": value, "options_group": group}}}
	}
	for _, c := range []struct {
		name, group, value, saved string
		want                      int
	}{
		{"组内", "m6", `["K1","P1"]`, "", 0},
		{"选了别组的值", "m7", `["K1","P1"]`, "", 1},
		{"没选组时不分组检查", "", `["K1","P7"]`, "", 0},
		{"组已取消引用", "old", `["K1","P7"]`, "", 0},
		{"别的节点在 m6 用过，不能放行 m7", "m7", `["K1"]`, `{"N1__b":{"t":{"src":"fixed","type":"slice","value":"[\"K1\"]","options_group":"m6"}}}`, 1},
		{"同一组以前保存过", "m7", `["K1"]`, `{"N1__a":{"t":{"src":"fixed","type":"slice","value":"[\"K1\"]","options_group":"m7"}}}`, 0},
	} {
		got := ExcludeSavedViolations(FindParamOptionViolations([]string{"N1__a"}, fixed(c.group, c.value), options), c.saved)
		if len(got) != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
		if c.want > 0 && !strings.Contains(ParamOptionViolationError(got).Error(), "「K1」，不属于所选的组「M7 标签」") {
			t.Errorf("%s: err = %v", c.name, ParamOptionViolationError(got))
		}
	}

	// M7 去掉 P1：选 M7 的要提醒，选 M6 的不受影响
	sets[1] = &OptionSetDef{Key: "m7", Name: "M7 标签", Options: []string{"P7"}}
	changed := resolve(ResolveActivityOptionGroups(args, sets), flat)
	if got := FindNewlyInvalidValues([]string{"N1__a"}, fixed("m7", `["P1"]`), options, changed); len(got) != 1 {
		t.Errorf("M7 仍在用 P1，应提醒: %v", got)
	}
	if got := FindNewlyInvalidValues([]string{"N1__a"}, fixed("m6", `["P1"]`), options, changed); len(got) != 0 {
		t.Errorf("M6 不受影响: %v", got)
	}
}
