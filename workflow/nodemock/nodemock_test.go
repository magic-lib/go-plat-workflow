package nodemock

import (
	"context"
	"strings"
	"testing"
)

func TestGenerateJSONMode(t *testing.T) {
	got, err := Generate(&Config{Enabled: true, Mode: ModeJSON, JSON: `{"exists":true,"member_id":9007199254740993,"rate":1.5,"list":[{"account_no":"001"}]}`}, nil)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	m := got.(map[string]any)
	if m["exists"] != true {
		t.Fatalf("exists = %v", m["exists"])
	}
	// 大整数不能丢精度
	if m["member_id"] != int64(9007199254740993) {
		t.Fatalf("member_id = %v (%T)", m["member_id"], m["member_id"])
	}
	if m["rate"] != 1.5 {
		t.Fatalf("rate = %v (%T)", m["rate"], m["rate"])
	}
	if l := m["list"].([]any); len(l) != 1 || l[0].(map[string]any)["account_no"] != "001" {
		t.Fatalf("list = %v", m["list"])
	}
}

func TestGenerateTemplateMode(t *testing.T) {
	tpl := `{"id":"{{UUID}}","n":{{Number 100 200}},"m":{{.Data.arguments.member_id}},"l":[{{range $i, $_ := Loop 3}}{{if $i}},{{end}}"{{Numerify "####"}}"{{end}}],"o":{{ToJSON .Data.arguments.obj}}}`
	args := map[string]any{"member_id": 42, "obj": map[string]any{"a": "b"}}
	got, err := Generate(&Config{Enabled: true, Mode: ModeTemplate, Template: tpl}, args)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	m := got.(map[string]any)
	if len(m["id"].(string)) != 36 {
		t.Fatalf("id = %v", m["id"])
	}
	if n := m["n"].(int64); n < 100 || n > 200 {
		t.Fatalf("n = %v", n)
	}
	if m["m"] != int64(42) {
		t.Fatalf("m = %v (%T)", m["m"], m["m"])
	}
	if l := m["l"].([]any); len(l) != 3 || len(l[0].(string)) != 4 {
		t.Fatalf("l = %v", m["l"])
	}
	if m["o"].(map[string]any)["a"] != "b" {
		t.Fatalf("o = %v", m["o"])
	}
}

func TestGenerateTemplateInvalidJSON(t *testing.T) {
	_, err := Generate(&Config{Enabled: true, Mode: ModeTemplate, Template: `{"a": {{Name}}}`}, nil)
	if err == nil || !strings.Contains(err.Error(), "不是合法的 JSON") {
		t.Fatalf("want invalid json error, got %v", err)
	}
	_, err = Generate(&Config{Enabled: true, Mode: ModeTemplate, Template: `{"a": {{NoSuchFunc}}}`}, nil)
	if err == nil || !strings.Contains(err.Error(), "模板") {
		t.Fatalf("want template error, got %v", err)
	}
}

func TestGenerateFieldsMode(t *testing.T) {
	cfg := &Config{Enabled: true, Mode: ModeFields, Fields: []Field{
		{Key: "exists", Type: "bool", Source: SourceFixed, Value: "true"},
		{Key: "amount", Type: "int64", Source: SourceFunc, Func: "number", Params: map[string]string{"min": "100", "max": "5000"}},
		{Key: "order_no", Type: "string", Source: SourceFunc, Func: "uuid"},
		{Key: "member_id", Type: "int64", Source: SourceArg, Value: "member_id"},
		{Key: "nested", Source: SourceArg, Value: "user.mobile"},
		{Key: "account_list", Type: "slice", Source: SourceJSON, Value: `[{"account_no":"1234567890"}]`},
		{Key: "tag", Source: SourceFunc, Func: "randomstring", Params: map[string]string{"strs": "a,b"}},
	}}
	args := map[string]any{"member_id": "4396893", "user": map[string]any{"mobile": "26097"}}
	got, err := Generate(cfg, args)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	m := got.(map[string]any)
	if m["exists"] != true {
		t.Fatalf("exists = %v (%T)", m["exists"], m["exists"])
	}
	if a, ok := m["amount"].(int64); !ok || a < 100 || a > 5000 {
		t.Fatalf("amount = %v (%T)", m["amount"], m["amount"])
	}
	if len(m["order_no"].(string)) != 36 {
		t.Fatalf("order_no = %v", m["order_no"])
	}
	// 按字段类型把入参转成 int64
	if m["member_id"] != int64(4396893) {
		t.Fatalf("member_id = %v (%T)", m["member_id"], m["member_id"])
	}
	if m["nested"] != "26097" {
		t.Fatalf("nested = %v", m["nested"])
	}
	if l := m["account_list"].([]any); l[0].(map[string]any)["account_no"] != "1234567890" {
		t.Fatalf("account_list = %v", m["account_list"])
	}
	if tag := m["tag"]; tag != "a" && tag != "b" {
		t.Fatalf("tag = %v", tag)
	}
}

func TestGenerateFieldsErrors(t *testing.T) {
	cases := map[string]Field{
		"未知的随机函数":  {Key: "a", Source: SourceFunc, Func: "no_such_func"},
		"numerify": {Key: "a", Source: SourceFunc, Func: "numerify"},
		"不能转换为":    {Key: "a", Type: "int64", Source: SourceFixed, Value: "abc"},
		"JSON":     {Key: "a", Source: SourceJSON, Value: "{bad"},
	}
	for want, f := range cases {
		_, err := Generate(&Config{Enabled: true, Mode: ModeFields, Fields: []Field{f}}, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("field %+v: want error containing %q, got %v", f, want, err)
		}
	}
}

func TestValidate(t *testing.T) {
	bad := []*Config{
		{Mode: "xxx"},
		{Mode: ModeJSON, JSON: "  "},
		{Mode: ModeJSON, JSON: "{bad"},
		{Mode: ModeTemplate, Template: ""},
		{Mode: ModeFields, Fields: []Field{{Key: "", Source: SourceFixed}}},
		{Mode: ModeFields, Fields: []Field{{Key: "a", Source: SourceFixed}, {Key: "a", Source: SourceFixed}}},
		{Mode: ModeFields, Fields: []Field{{Key: "a", Source: "xxx"}}},
		{Mode: ModeFields, Fields: []Field{{Key: "a", Source: SourceFunc}}},
	}
	for _, c := range bad {
		if err := c.Validate(); err == nil {
			t.Fatalf("want error for %+v", c)
		}
	}
	good := []*Config{
		{Mode: ModeJSON, JSON: `{"a":1}`},
		{Mode: ModeTemplate, Template: `{"a":{{Number 1 2}}}`},
		{Mode: ModeFields, Fields: []Field{{Key: "a", Source: SourceFunc, Func: "uuid"}}},
		{Mode: ModeFields},
	}
	for _, c := range good {
		if err := c.Validate(); err != nil {
			t.Fatalf("unexpected error for %+v: %v", c, err)
		}
	}
}

func TestContext(t *testing.T) {
	ctx := WithConfigs(context.Background(), "R000001", map[string]*Config{
		"N1__a": {Enabled: true, Mode: ModeJSON, JSON: `{}`},
		"N2__b": {Enabled: false, Mode: ModeJSON, JSON: `{}`},
	})
	if ConfigFor(ctx, "R000001", "", "", "N1__a") == nil || ConfigFor(ctx, "R000001", "R000001", "", "N1__a") == nil {
		t.Fatal("want config for enabled node of the root chain")
	}
	if ConfigFor(ctx, "R000001", "", "", "N2__b") != nil {
		t.Fatal("disabled node must not be mocked")
	}
	// 子链里的节点、被调用根链里的节点不使用本根链的 Mock
	if ConfigFor(ctx, "R000001", "F000001", "", "N1__a") != nil ||
		ConfigFor(ctx, "R000001", "", "F000001__x", "N1__a") != nil ||
		ConfigFor(ctx, "R000002", "", "", "N1__a") != nil {
		t.Fatal("only nodes of the mocked root chain itself use mock")
	}
	if ConfigFor(context.Background(), "R000001", "", "", "N1__a") != nil || ConfigFor(nil, "R000001", "", "", "N1__a") != nil {
		t.Fatal("no config without mock context")
	}
	if got := WithConfigs(context.Background(), "R000001", nil); got.Value(ctxKey{}) != nil {
		t.Fatal("empty configs must not be stored")
	}
}

func TestListFuncs(t *testing.T) {
	funcs := ListFuncs()
	if len(funcs) < 200 {
		t.Fatalf("too few funcs: %d", len(funcs))
	}
	var number *FuncInfo
	for i := range funcs {
		if funcs[i].Name == "number" {
			number = &funcs[i]
		}
		for _, p := range funcs[i].Params {
			if !supportedParamTypes[p.Type] {
				t.Fatalf("func %s has unsupported param type %s", funcs[i].Name, p.Type)
			}
		}
		if i > 0 && (funcs[i-1].Category > funcs[i].Category ||
			(funcs[i-1].Category == funcs[i].Category && funcs[i-1].Name > funcs[i].Name)) {
			t.Fatalf("funcs not sorted at %d", i)
		}
	}
	if number == nil || len(number.Params) != 2 || number.Params[0].Field != "min" {
		t.Fatalf("number func = %+v", number)
	}
}

func TestPreview(t *testing.T) {
	samples, err := Preview(&Config{Mode: ModeFields, Fields: []Field{{Key: "id", Source: SourceFunc, Func: "uuid"}}}, nil, 3)
	if err != nil || len(samples) != 3 {
		t.Fatalf("Preview = %v, %v", samples, err)
	}
	if _, err := Preview(&Config{Mode: ModeJSON, JSON: "{bad"}, nil, 3); err == nil {
		t.Fatal("want validate error")
	}
}

func TestCheckResponses(t *testing.T) {
	defs := []ResponseDef{{Key: "exists", Type: "bool"}, {Key: "amount", Type: "int64"}, {Key: "list", Type: "slice"}, {Key: "name", Type: "string"}}
	warns := CheckResponses(map[string]any{"exists": "yes", "amount": int64(3), "list": []any{}}, defs)
	joined := strings.Join(warns, ";")
	if !strings.Contains(joined, "exists") || !strings.Contains(joined, "name") || strings.Contains(joined, "amount") || strings.Contains(joined, "list") {
		t.Fatalf("warns = %v", warns)
	}
	if w := CheckResponses("str", defs); len(w) != 1 {
		t.Fatalf("non-object warns = %v", w)
	}
}

func TestParseConfigs(t *testing.T) {
	for _, in := range []string{"", " ", "null"} {
		if m, err := ParseConfigs(in); err != nil || m != nil {
			t.Fatalf("ParseConfigs(%q) = %v, %v", in, m, err)
		}
	}
	m, err := ParseConfigs(`{"N1__a":{"enabled":true,"mode":"json","json":"{}","relation":"True"}}`)
	if err != nil || m["N1__a"] == nil || !m["N1__a"].Enabled || m["N1__a"].Relation != "True" {
		t.Fatalf("ParseConfigs = %+v, %v", m, err)
	}
	if _, err := ParseConfigs("{bad"); err == nil {
		t.Fatal("want parse error")
	}
}

func TestTemplateFake(t *testing.T) {
	tpl := `{"amount":{{ToJSON (Fake "number" "min" "100" "max" "200")}},"id":{{ToJSON (Fake "uuid")}},"m":{{ToJSON (index .Data.arguments "user" "mobile")}}}`
	got, err := Generate(&Config{Mode: ModeTemplate, Template: tpl}, map[string]any{"user": map[string]any{"mobile": "26097"}})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	m := got.(map[string]any)
	if a := m["amount"].(int64); a < 100 || a > 200 {
		t.Fatalf("amount = %v", a)
	}
	if len(m["id"].(string)) != 36 || m["m"] != "26097" {
		t.Fatalf("got = %v", m)
	}
	if _, err := Generate(&Config{Mode: ModeTemplate, Template: `{"a":{{Fake "number" "min"}}}`}, nil); err == nil || !strings.Contains(err.Error(), "成对") {
		t.Fatalf("want pair error, got %v", err)
	}
}

func TestWithoutConfigs(t *testing.T) {
	ctx := WithConfigs(context.Background(), "R000001", map[string]*Config{"N1__a": {Enabled: true, Mode: ModeJSON, JSON: `{}`}})
	if ConfigFor(WithoutConfigs(ctx), "R000001", "", "", "N1__a") != nil {
		t.Fatal("release execution must not use mock")
	}
	plain := context.Background()
	if WithoutConfigs(plain) != plain || WithoutConfigs(nil) != nil {
		t.Fatal("context without mock should be returned as is")
	}
}
