// Package nodemock 节点 Mock：根链草稿调试执行时，按节点实例配置的 Mock 生成返回值，跳过节点的真实执行。
//
// 三种写法：
//   - fields：按字段逐个配置来源（固定值 / gofakeit 随机函数 / 取入参 / 固定 JSON）
//   - template：Go 模板，可用 gofakeit 的全部模板函数，以及 Fake、Loop、ToJSON；入参用 {{.Data.arguments.xxx}} 取
//   - json：固定 JSON
//
// Mock 只在编排页调试执行（草稿）且打开「使用 Mock」时生效，发布版本执行与 invoke 调用不会用到。
package nodemock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"text/template"

	"github.com/brianvoe/gofakeit/v7"
	"github.com/magic-lib/go-plat-utils/conv"
)

// Mock 写法
const (
	ModeFields   = "fields"
	ModeTemplate = "template"
	ModeJSON     = "json"
)

// 字段值来源（fields 写法）
const (
	SourceFixed = "fixed"
	SourceFunc  = "func"
	SourceArg   = "arg"
	SourceJSON  = "json"
)

// EventID 节点日志里标记本次是 Mock 返回值（wf_node_logs.event_id）。
const EventID = "mock"

// MaxPreviewSamples 预览最多生成的样例数。
const MaxPreviewSamples = 10

// Config 单个节点实例的 Mock 配置。
type Config struct {
	// Enabled 是否对该节点使用 Mock
	Enabled bool `json:"enabled"`
	// Mode 写法：fields / template / json
	Mode string `json:"mode"`
	// Fields fields 写法的字段配置
	Fields []Field `json:"fields,omitempty"`
	// Template template 写法的 Go 模板
	Template string `json:"template,omitempty"`
	// JSON json 写法的固定返回值
	JSON string `json:"json,omitempty"`
	// Relation 节点执行后往下走的连接（如 Success / True / 自定义值）；为空时按节点的路由条件求值，没有路由条件走 Success
	Relation string `json:"relation,omitempty"`
}

// Field fields 写法里一个返回字段的配置。
type Field struct {
	// Key 返回字段名
	Key string `json:"key"`
	// Type 字段类型（与返回值定义一致，如 string / int64 / bool）；设置后生成的值按该类型转换
	Type string `json:"type,omitempty"`
	// Source 值来源：fixed / func / arg / json
	Source string `json:"source"`
	// Value fixed：固定值；arg：入参路径（如 member_id、user.mobile）；json：JSON 文本
	Value string `json:"value,omitempty"`
	// Func func：gofakeit 函数名（如 uuid、number）
	Func string `json:"func,omitempty"`
	// Params func：函数参数，key 为参数名；数组类型参数用英文逗号分隔
	Params map[string]string `json:"params,omitempty"`
}

// Validate 校验配置是否完整，不生成数据。
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("mock 配置为空")
	}
	switch c.Mode {
	case ModeJSON:
		if strings.TrimSpace(c.JSON) == "" {
			return errors.New("固定 JSON 不能为空")
		}
		if _, err := decodeJSON(c.JSON); err != nil {
			return fmt.Errorf("固定 JSON 不是合法的 JSON: %w", err)
		}
	case ModeTemplate:
		if strings.TrimSpace(c.Template) == "" {
			return errors.New("模板不能为空")
		}
		if _, err := template.New("mock").Funcs(templateFuncNames()).Parse(c.Template); err != nil {
			return fmt.Errorf("模板语法错误: %w", err)
		}
	case ModeFields:
		seen := make(map[string]bool, len(c.Fields))
		for i, f := range c.Fields {
			key := strings.TrimSpace(f.Key)
			if key == "" {
				return fmt.Errorf("第 %d 个字段名为空", i+1)
			}
			if seen[key] {
				return fmt.Errorf("字段 %s 重复", key)
			}
			seen[key] = true
			switch f.Source {
			case SourceFixed, SourceArg:
			case SourceJSON:
				if _, err := decodeJSON(f.Value); err != nil {
					return fmt.Errorf("字段 %s 的 JSON 不是合法的 JSON: %w", key, err)
				}
			case SourceFunc:
				if strings.TrimSpace(f.Func) == "" {
					return fmt.Errorf("字段 %s 未选择随机函数", key)
				}
			default:
				return fmt.Errorf("字段 %s 的值来源 %q 不支持", key, f.Source)
			}
		}
	default:
		return fmt.Errorf("mock 写法 %q 不支持，可选 fields / template / json", c.Mode)
	}
	return nil
}

// Generate 按配置生成一次返回值。arguments 为节点本次执行的入参。
func Generate(c *Config, arguments map[string]any) (any, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	faker := gofakeit.New(0)
	switch c.Mode {
	case ModeJSON:
		return decodeJSON(c.JSON)
	case ModeTemplate:
		return renderTemplate(faker, c.Template, arguments)
	default:
		out := make(map[string]any, len(c.Fields))
		for _, f := range c.Fields {
			v, err := generateField(faker, f, arguments)
			if err != nil {
				return nil, fmt.Errorf("字段 %s: %w", f.Key, err)
			}
			out[strings.TrimSpace(f.Key)] = v
		}
		return out, nil
	}
}

// Preview 按配置连续生成 n 次返回值（n 限制在 1 ~ MaxPreviewSamples）。
func Preview(c *Config, arguments map[string]any, n int) ([]any, error) {
	if n < 1 {
		n = 1
	}
	if n > MaxPreviewSamples {
		n = MaxPreviewSamples
	}
	samples := make([]any, 0, n)
	for i := 0; i < n; i++ {
		v, err := Generate(c, arguments)
		if err != nil {
			return nil, err
		}
		samples = append(samples, v)
	}
	return samples, nil
}

func generateField(faker *gofakeit.Faker, f Field, arguments map[string]any) (any, error) {
	var raw any
	switch f.Source {
	case SourceFixed:
		raw = f.Value
		if strings.TrimSpace(f.Type) == "" {
			return raw, nil
		}
	case SourceJSON:
		return decodeJSON(f.Value)
	case SourceArg:
		v, ok := lookupPath(arguments, strings.TrimSpace(f.Value))
		if !ok {
			return nil, fmt.Errorf("入参中没有 %s", f.Value)
		}
		raw = v
	case SourceFunc:
		v, err := callFunc(faker, f.Func, f.Params)
		if err != nil {
			return nil, err
		}
		raw = v
	}
	return convertType(raw, f.Type)
}

// convertType 按字段类型转换；类型为空或 any 时原样返回。
func convertType(raw any, typ string) (any, error) {
	typ = strings.TrimSpace(typ)
	if typ == "" || strings.EqualFold(typ, "any") || strings.EqualFold(typ, "interface{}") {
		return raw, nil
	}
	v, ok := conv.ConvertForTypeString(typ, raw)
	if !ok {
		return nil, fmt.Errorf("值 %v 不能转换为 %s", raw, typ)
	}
	return v, nil
}

func callFunc(faker *gofakeit.Faker, name string, params map[string]string) (any, error) {
	name = strings.TrimSpace(name)
	info := gofakeit.GetFuncLookup(name)
	if info == nil {
		return nil, fmt.Errorf("未知的随机函数 %s", name)
	}
	mp := gofakeit.MapParams{}
	for _, p := range info.Params {
		v, ok := params[p.Field]
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		if strings.HasPrefix(p.Type, "[]") {
			var items []string
			for _, s := range strings.Split(v, ",") {
				if s = strings.TrimSpace(s); s != "" {
					items = append(items, s)
				}
			}
			mp[p.Field] = items
			continue
		}
		mp[p.Field] = gofakeit.MapParamsValue{v}
	}
	v, err := info.Generate(faker, &mp, info)
	if err != nil {
		return nil, fmt.Errorf("随机函数 %s 执行失败（检查必填参数）: %w", name, err)
	}
	return v, nil
}

// renderTemplate 渲染模板并把结果解析为 JSON。
func renderTemplate(faker *gofakeit.Faker, tpl string, arguments map[string]any) (any, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	out, err := faker.Template(tpl, &gofakeit.TemplateOptions{
		Data:  map[string]any{"arguments": arguments},
		Funcs: templateFuncs(faker),
	})
	if err != nil {
		return nil, fmt.Errorf("模板执行失败: %w", err)
	}
	v, err := decodeJSON(out)
	if err != nil {
		return nil, fmt.Errorf("模板生成的结果不是合法的 JSON（%s）: %w", truncate(out, 200), err)
	}
	return v, nil
}

// templateFuncs 在 gofakeit 模板函数之外补充的函数。
// gofakeit 自带 JSON 方法，这里用 ToJSON 避免覆盖它。
func templateFuncs(faker *gofakeit.Faker) template.FuncMap {
	return template.FuncMap{
		// Fake 按 gofakeit 函数列表里的函数名调用随机函数，参数按「参数名, 值」成对传，
		// 如 {{Fake "number" "min" "100" "max" "5000"}}；与字段表格「随机函数」用的是同一套函数名
		"Fake": func(name string, kv ...string) (any, error) {
			if len(kv)%2 != 0 {
				return nil, fmt.Errorf("Fake %s 的参数要按「参数名, 值」成对传", name)
			}
			params := make(map[string]string, len(kv)/2)
			for i := 0; i < len(kv); i += 2 {
				params[kv[i]] = kv[i+1]
			}
			return callFunc(faker, name, params)
		},
		// Loop 生成 n 个元素的切片，配合 range 生成指定条数的列表
		"Loop": func(n int) []int {
			if n < 0 {
				n = 0
			}
			return make([]int, n)
		},
		// ToJSON 把任意值序列化为 JSON（如把入参里的对象原样放进返回值）
		"ToJSON": func(v any) (string, error) {
			b, err := json.Marshal(v)
			return string(b), err
		},
	}
}

// gofakeitTemplateExtras gofakeit 模板里在 Faker 方法之外额外提供的函数名（见 gofakeit template.go）。
var gofakeitTemplateExtras = []string{
	"IntRange", "SliceAny", "SliceF32", "SliceInt", "SliceString", "SliceUInt",
	"ToDate", "ToFloat", "ToInt", "ToLower", "ToString", "ToUpper",
}

// templateFuncNames 只用于模板语法校验：gofakeit 的模板函数名（Faker 上有返回值的方法 + 额外函数）+ 补充函数。
// 只校验函数名是否存在，占位实现不会被调用。
func templateFuncNames() template.FuncMap {
	fm := template.FuncMap{}
	placeholder := func(...any) any { return nil }
	t := reflect.TypeOf(gofakeit.New(0))
	for i := 0; i < t.NumMethod(); i++ {
		m := t.Method(i)
		if m.Type.NumOut() > 0 {
			fm[m.Name] = placeholder
		}
	}
	for _, name := range gofakeitTemplateExtras {
		fm[name] = placeholder
	}
	for k, v := range templateFuncs(nil) {
		fm[k] = v
	}
	return fm
}

// decodeJSON 解析 JSON；整数保留为 int64（避免大整数丢精度），小数为 float64。
func decodeJSON(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("JSON 后面还有多余内容")
	}
	return normalizeNumbers(v), nil
}

func normalizeNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	case map[string]any:
		for k, item := range t {
			t[k] = normalizeNumbers(item)
		}
		return t
	case []any:
		for i, item := range t {
			t[i] = normalizeNumbers(item)
		}
		return t
	default:
		return v
	}
}

// lookupPath 按 "." 路径从入参中取值，如 user.mobile。
func lookupPath(m map[string]any, path string) (any, bool) {
	if path == "" || m == nil {
		return nil, false
	}
	if v, ok := m[path]; ok {
		return v, true
	}
	var cur any = m
	for _, seg := range strings.Split(path, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = mm[seg]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// ============================================================
// 执行上下文
// ============================================================

type ctxKey struct{}

type ctxValue struct {
	rootChainID string
	configs     map[string]*Config
}

// WithConfigs 把本次调试执行要用的 Mock 配置放进 context（只保留开启的）。
// rootChainID 为被调试的根链，只有该根链自己的节点（不含子链里、被调用根链里的节点）会使用 Mock。
func WithConfigs(ctx context.Context, rootChainID string, configs map[string]*Config) context.Context {
	enabled := make(map[string]*Config, len(configs))
	for id, c := range configs {
		if c != nil && c.Enabled {
			enabled[id] = c
		}
	}
	if len(enabled) == 0 {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, &ctxValue{rootChainID: rootChainID, configs: enabled})
}

// WithoutConfigs 去掉 context 里的 Mock 配置：发布版本执行（invoke、调用根链节点等）一律不用 Mock，
// 即使上游 context 带着草稿调试的 Mock 配置也不生效，避免线上出问题。
func WithoutConfigs(ctx context.Context) context.Context {
	if ctx == nil {
		return ctx
	}
	if v, ok := ctx.Value(ctxKey{}).(*ctxValue); !ok || v == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, (*ctxValue)(nil))
}

// ConfigFor 返回节点实例在本次执行中的 Mock 配置；不使用 Mock 时返回 nil。
// rootChainID 为本次执行的根链（执行元数据 root_chain_id），chainID 为节点所在链（主链节点为空），
// callPath 为子链调用路径（主链节点为空）。只有被调试根链自己的节点使用 Mock：
// 子链里的节点、调用根链节点启动的其他根链里的节点都不使用。
func ConfigFor(ctx context.Context, rootChainID, chainID, callPath, nodeID string) *Config {
	if ctx == nil {
		return nil
	}
	v, ok := ctx.Value(ctxKey{}).(*ctxValue)
	if !ok || v == nil {
		return nil
	}
	if rootChainID != v.rootChainID || callPath != "" || (chainID != "" && chainID != rootChainID) {
		return nil
	}
	return v.configs[nodeID]
}

// ParseConfigs 解析根链草稿里保存的 node_mock_overrides（空串、null 视为没有配置）。
func ParseConfigs(s string) (map[string]*Config, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		return nil, nil
	}
	out := make(map[string]*Config)
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("解析节点 Mock 配置失败: %w", err)
	}
	return out, nil
}

// ============================================================
// 随机函数列表（供编排页下拉选择）
// ============================================================

// FuncInfo 一个 gofakeit 随机函数的说明。
type FuncInfo struct {
	Name        string      `json:"name"`
	Display     string      `json:"display"`
	Category    string      `json:"category"`
	Description string      `json:"description"`
	Example     string      `json:"example"`
	Output      string      `json:"output"`
	Params      []FuncParam `json:"params"`
}

// FuncParam 随机函数的一个参数。
type FuncParam struct {
	Field       string   `json:"field"`
	Display     string   `json:"display"`
	Type        string   `json:"type"`
	Optional    bool     `json:"optional"`
	Default     string   `json:"default"`
	Options     []string `json:"options,omitempty"`
	Description string   `json:"description"`
}

// supportedParamTypes 编排页能用输入框填写的参数类型；参数含其他类型（如 map、结构体）的函数不列出。
var supportedParamTypes = map[string]bool{
	"string": true, "int": true, "uint": true, "float": true, "bool": true,
	"[]string": true, "[]int": true, "[]uint": true, "[]float": true,
}

// ListFuncs 列出可用的随机函数，按分类、函数名排序。
func ListFuncs() []FuncInfo {
	var out []FuncInfo
	for name, info := range gofakeit.FuncLookups {
		params := make([]FuncParam, 0, len(info.Params))
		ok := true
		for _, p := range info.Params {
			if !supportedParamTypes[p.Type] {
				ok = false
				break
			}
			params = append(params, FuncParam{
				Field: p.Field, Display: p.Display, Type: p.Type, Optional: p.Optional,
				Default: p.Default, Options: p.Options, Description: p.Description,
			})
		}
		if !ok {
			continue
		}
		out = append(out, FuncInfo{
			Name: name, Display: info.Display, Category: info.Category, Description: info.Description,
			Example: info.Example, Output: info.Output, Params: params,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ============================================================
// 与返回值定义比对
// ============================================================

// ResponseDef 节点返回值定义里的一个字段。
type ResponseDef struct {
	Key  string `json:"key"`
	Type string `json:"type"`
}

// CheckResponses 比对生成的返回值与返回值定义，返回提示（缺字段、类型不符）；类型未知的字段不比对。
func CheckResponses(sample any, defs []ResponseDef) []string {
	if len(defs) == 0 {
		return nil
	}
	m, ok := sample.(map[string]any)
	if !ok {
		return []string{"返回值不是对象，节点返回值定义的字段都取不到"}
	}
	var warns []string
	for _, d := range defs {
		key := strings.TrimSpace(d.Key)
		if key == "" {
			continue
		}
		v, exists := m[key]
		if !exists {
			warns = append(warns, fmt.Sprintf("缺少返回值定义里的字段 %s", key))
			continue
		}
		if v == nil {
			continue
		}
		if want := typeKind(d.Type); want != "" && want != valueKind(v) {
			warns = append(warns, fmt.Sprintf("字段 %s 定义为 %s，生成的是 %T", key, d.Type, v))
		}
	}
	return warns
}

func typeKind(typ string) string {
	t := strings.ToLower(strings.TrimSpace(typ))
	switch {
	case t == "string":
		return "string"
	case t == "bool" || t == "boolean":
		return "bool"
	case strings.HasPrefix(t, "int") || strings.HasPrefix(t, "uint") || strings.HasPrefix(t, "float") || t == "number":
		return "number"
	case t == "slice" || t == "array" || t == "list" || strings.HasPrefix(t, "[]"):
		return "slice"
	case t == "map" || t == "object" || t == "struct" || strings.HasPrefix(t, "map["):
		return "map"
	}
	return ""
}

func valueKind(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case bool:
		return "bool"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		return "number"
	case []any:
		return "slice"
	case map[string]any:
		return "map"
	}
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(v)
	s := strings.TrimSpace(buf.String())
	switch {
	case strings.HasPrefix(s, "["):
		return "slice"
	case strings.HasPrefix(s, "{"):
		return "map"
	}
	return ""
}
