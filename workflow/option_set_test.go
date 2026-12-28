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
	if got, want := ActivityOptionRefs(args), map[string]string{"remark": "audit_remark", "gone": "missing"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %v, want %v", got, want)
	}
}

// 只报因这次修改才失效的值：原本就不在列表里的旧值不报
func TestFindNewlyInvalidValues(t *testing.T) {
	overrides := map[string]map[string]any{
		"N1__a": {"remark": "A"}, "N1__b": {"remark": "B"}, "N1__c": {"remark": "历史值"}, "N1__removed": {"remark": "A"},
	}
	options := func(v ...string) map[string]map[string][]string {
		return map[string]map[string][]string{"N1": {"remark": v}}
	}
	got := FindNewlyInvalidValues([]string{"N1__a", "N1__b", "N1__c"}, overrides, options("A", "B"), options("B", "C"))
	if want := []ParamOptionViolation{{InstanceID: "N1__a", Key: "remark", Value: "A"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
