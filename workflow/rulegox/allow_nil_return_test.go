package rulegox

import (
	"reflect"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow/config"
)

func TestExecActivityResponse_NilNotAllowed(t *testing.T) {
	w := &MQWorker{}
	rvs := []*config.ReturnValue{{Key: "user_id", Type: "int64"}}
	data, err := w.execActivityResponse("ns/act", nil, nil, rvs, "trace", false)
	if err == nil {
		t.Fatalf("expected error when nil not allowed, got data=%v", data)
	}
}

func TestExecActivityResponse_NilAllowedObject(t *testing.T) {
	w := &MQWorker{}
	rvs := []*config.ReturnValue{
		{Key: "user_id", Type: "int64"},
		{Key: "mobile", Type: "string"},
		{Key: "tags", Type: "slice"},
	}
	data, err := w.execActivityResponse("ns/act", nil, nil, rvs, "trace", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("expected new object map, got %T(%v)", data, data)
	}
	if m["mobile"] != "" {
		t.Errorf("mobile want empty string, got %#v", m["mobile"])
	}
	if v, ok := m["user_id"]; !ok || reflect.ValueOf(v).Convert(reflect.TypeOf(int64(0))).Int() != 0 {
		t.Errorf("user_id want 0, got %#v", m["user_id"])
	}
	if s, ok := m["tags"].([]any); !ok || len(s) != 0 {
		t.Errorf("tags want empty slice, got %#v", m["tags"])
	}
}

func TestExecActivityResponse_NilAllowedScalar(t *testing.T) {
	w := &MQWorker{}
	data, err := w.execActivityResponse("ns/act", nil, nil, []*config.ReturnValue{{Key: "", Type: "bool"}}, "trace", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if data != false {
		t.Errorf("want false, got %#v", data)
	}
}

func TestNilReturnPlaceholder(t *testing.T) {
	cases := []struct {
		name string
		rvs  []*config.ReturnValue
		want any
	}{
		{"named key -> new object", []*config.ReturnValue{{Key: "a", Type: "string"}}, map[string]any{}},
		{"scalar string", []*config.ReturnValue{{Key: "", Type: "string"}}, ""},
		{"scalar map -> new object", []*config.ReturnValue{{Key: "", Type: "map"}}, map[string]any{}},
		{"scalar no type -> new object", []*config.ReturnValue{{Key: ""}}, map[string]any{}},
		{"nil item skipped", []*config.ReturnValue{nil, {Key: "b"}}, map[string]any{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := nilReturnPlaceholder(c.rvs)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %#v, want %#v", got, c.want)
			}
		})
	}
}

// 返回值 key 支持 "." 嵌套路径：顶层同名字段为零值时，按路径从嵌套对象取值并按类型转换、重命名输出；
// 完整 key 本身存在时优先取完整 key；路径不存在时按类型补零值。
func TestExecActivityResponse_NestedKeyPath(t *testing.T) {
	w := &MQWorker{}
	resp := map[string]any{
		"group_code": "",
		"member_id":  0,
		"group_info": map[string]any{"group_code": "PMEC"},
		"member":     map[string]any{"member_id": 4396893},
		"a.b":        "flat",
		"a":          map[string]any{"b": "nested"},
		"is_member":  false,
	}
	rvs := []*config.ReturnValue{
		{Name: "group_code", Key: "group_info.group_code", Type: "string"},
		{Name: "member_id", Key: "member.member_id", Type: "int64"},
		{Name: "flat_first", Key: "a.b", Type: "string"},
		{Name: "missing", Key: "group_info.not_exist", Type: "string"},
		{Name: "not_object", Key: "is_member.x", Type: "int64"},
		{Name: "is_member", Key: "is_member", Type: "bool"},
	}
	data, err := w.execActivityResponse("ns/act", resp, nil, rvs, "trace", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %T(%v)", data, data)
	}
	if m["group_code"] != "PMEC" {
		t.Errorf("group_code want PMEC, got %#v", m["group_code"])
	}
	if v := reflect.ValueOf(m["member_id"]); !v.IsValid() || v.Convert(reflect.TypeOf(int64(0))).Int() != 4396893 {
		t.Errorf("member_id want 4396893, got %#v", m["member_id"])
	}
	if m["flat_first"] != "flat" {
		t.Errorf("flat_first want flat, got %#v", m["flat_first"])
	}
	if m["missing"] != "" {
		t.Errorf("missing want empty string, got %#v", m["missing"])
	}
	if v := reflect.ValueOf(m["not_object"]); !v.IsValid() || v.Convert(reflect.TypeOf(int64(0))).Int() != 0 {
		t.Errorf("not_object want 0, got %#v", m["not_object"])
	}
	if m["is_member"] != false {
		t.Errorf("is_member want false, got %#v", m["is_member"])
	}
}

// 允许返回空时，对象返回值附带 _exists：返回 nil 为 false，正常返回为 true；未开启时不附带。
func TestExecActivityResponse_NilReturnExists(t *testing.T) {
	w := &MQWorker{}
	rvs := []*config.ReturnValue{{Key: "user_id", Type: "int64"}}

	data, err := w.execActivityResponse("ns/act", nil, nil, rvs, "trace", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m, _ := data.(map[string]any); m[NilReturnExistsKey] != false {
		t.Errorf("nil return: %s want false, got %#v", NilReturnExistsKey, data)
	}

	data, err = w.execActivityResponse("ns/act", map[string]any{"user_id": 7, NilReturnExistsKey: "x"}, nil, rvs, "trace", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m, _ := data.(map[string]any); m[NilReturnExistsKey] != true {
		t.Errorf("object return: %s want true, got %#v", NilReturnExistsKey, data)
	}

	data, err = w.execActivityResponse("ns/act", map[string]any{"user_id": 7}, nil, rvs, "trace", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m, _ := data.(map[string]any); m != nil {
		if _, ok := m[NilReturnExistsKey]; ok {
			t.Errorf("allow nil off: %s should not be added, got %#v", NilReturnExistsKey, data)
		}
	}

	data, err = w.execActivityResponse("ns/act", nil, nil, []*config.ReturnValue{{Key: "", Type: "bool"}}, "trace", true)
	if err != nil || data != false {
		t.Errorf("scalar return should stay scalar, got %#v err=%v", data, err)
	}
}
