package workflow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/magic-lib/go-plat-utils/conv"
)

// 参数可选值：在 Activity 的参数定义里维护，自己填写（arguments[].options）或引用公共可选值（arguments[].options_ref），
// 节点参数顺着「Activity 参数 → 引用节点参数」的绑定关系自动继承，不在节点或链上另存副本。

// ErrParamValueNotInOptions 编排里新填的固定值不在参数的可选值列表中
var ErrParamValueNotInOptions = fmt.Errorf("参数值不在可选值中")

// nodeParamRefPattern 匹配引用本节点参数的写法：{{arguments.key}}，以及旧写法 {{key}}
var nodeParamRefPattern = regexp.MustCompile(`^\{\{\s*(?:arguments\.)?([^{}.\s]+)\s*\}\}$`)

// ActivityOptionKey 按命名空间 + 活动名称定位 Activity 的可选值
func ActivityOptionKey(actNamespace, actName string) string {
	return actNamespace + "|" + actName
}

// ActivityParamOptions 提取 Activity 参数定义里自己填写的可选值（参数 key -> 可选值），去掉空白项与重复项。
// 没有任何参数设置可选值时返回 nil。
func ActivityParamOptions(arguments json.RawMessage) map[string][]string {
	return ResolveActivityParamOptions(arguments, nil)
}

// ResolveActivityParamOptions 同 ActivityParamOptions，并把引用公共可选值（options_ref）的参数换成 sets 里的列表，引用多份时合并。
// sets 为公共可选值 key -> 可选值；引用的公共可选值不存在时不限制。
func ResolveActivityParamOptions(arguments json.RawMessage, sets map[string][]string) map[string][]string {
	var out map[string][]string
	for _, it := range parseActivityOptionItems(arguments) {
		if it.Key == "" {
			continue
		}
		var opts []string
		if refs := it.refs(); len(refs) == 0 {
			opts = normalizeOptions(it.Options)
		} else {
			for _, ref := range refs {
				opts = append(opts, sets[ref]...)
			}
			opts = normalizeOptions(opts)
		}
		if len(opts) == 0 {
			continue
		}
		if out == nil {
			out = make(map[string][]string)
		}
		out[it.Key] = opts
	}
	return out
}

type activityOptionItem struct {
	Key        string `json:"key"`
	Options    []any  `json:"options"`
	OptionsRef string `json:"options_ref"`
}

// refs 引用的公共可选值 key，多份用逗号分隔
func (it activityOptionItem) refs() []string {
	return normalizeOptions(strings.Split(it.OptionsRef, ","))
}

// OptionGroup 一组可选值。参数引用了多份公共可选值时，编排里先选组，再从这组里选值
type OptionGroup struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Options []string `json:"options"`
}

// ResolveActivityOptionGroups 提取 Activity 参数引用的各组公共可选值（参数 key -> 组），只返回引用了多组的参数。
func ResolveActivityOptionGroups(arguments json.RawMessage, sets []*OptionSetDef) map[string][]OptionGroup {
	byKey := make(map[string]*OptionSetDef, len(sets))
	for _, set := range sets {
		byKey[set.Key] = set
	}
	var out map[string][]OptionGroup
	for param, refs := range ActivityOptionRefs(arguments) {
		var groups []OptionGroup
		for _, ref := range refs {
			if set := byKey[ref]; set != nil && len(set.Options) > 0 {
				groups = append(groups, OptionGroup{Key: set.Key, Name: set.Name, Options: set.Options})
			}
		}
		if len(groups) < 2 {
			continue
		}
		if out == nil {
			out = make(map[string][]OptionGroup)
		}
		out[param] = groups
	}
	return out
}

func parseActivityOptionItems(arguments json.RawMessage) []activityOptionItem {
	var items []activityOptionItem
	if err := json.Unmarshal(unwrapJSONString(arguments), &items); err != nil {
		return nil
	}
	return items
}

// normalizeOptions 去掉首尾空格、空白项与重复项
func normalizeOptions[T any](list []T) []string {
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, o := range list {
		s := strings.TrimSpace(conv.String(o))
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// ResolveParamOptions 按节点内各 Activity 的参数绑定，算出每个节点参数的可选值（节点参数 key -> 可选值）。
// activityOptions 的 key 为 ActivityOptionKey。同一节点参数被多个有可选值的参数引用时取交集；
// 交集为空说明各 Activity 的要求互相矛盾，此时不限制，避免参数无值可选。
func (n *NodeDef) ResolveParamOptions(activityOptions map[string]map[string][]string) map[string][]string {
	if len(activityOptions) == 0 {
		return nil
	}
	resolved := make(map[string][]string)
	for _, b := range n.activityParamBinds() {
		opts := activityOptions[b.activity][b.activityParam]
		if len(opts) == 0 {
			continue
		}
		if prev, ok := resolved[b.nodeParam]; ok {
			opts = intersectOptions(prev, opts)
		}
		resolved[b.nodeParam] = opts
	}
	for k, opts := range resolved {
		if len(opts) == 0 {
			delete(resolved, k)
		}
	}
	if len(resolved) == 0 {
		return nil
	}
	return resolved
}

// ResolveParamOptionGroups 算出每个节点参数可以选的组（节点参数 key -> 组），只返回有多组可选的参数。
// options 为 ResolveParamOptions 的结果：参数还受其它 Activity 限制时，各组只保留其中的值。
// 多个 Activity 都分了组时，以第一个的分组为准。
func (n *NodeDef) ResolveParamOptionGroups(activityGroups map[string]map[string][]OptionGroup, options map[string][]string) map[string][]OptionGroup {
	if len(activityGroups) == 0 || len(options) == 0 {
		return nil
	}
	resolved := make(map[string][]OptionGroup)
	for _, b := range n.activityParamBinds() {
		if _, ok := resolved[b.nodeParam]; ok {
			continue
		}
		var groups []OptionGroup
		for _, g := range activityGroups[b.activity][b.activityParam] {
			if g.Options = intersectOptions(g.Options, options[b.nodeParam]); len(g.Options) > 0 {
				groups = append(groups, g)
			}
		}
		if len(groups) > 1 {
			resolved[b.nodeParam] = groups
		}
	}
	if len(resolved) == 0 {
		return nil
	}
	return resolved
}

// activityParamBind 节点内一处「Activity 参数引用节点参数」的绑定
type activityParamBind struct {
	activity, activityParam, nodeParam string // activity 为 ActivityOptionKey
}

func (n *NodeDef) activityParamBinds() []activityParamBind {
	if n == nil || len(n.Configuration) == 0 {
		return nil
	}
	type activityItem struct {
		ActNamespace string          `json:"act_namespace"`
		ActName      string          `json:"act_name"`
		Arguments    json.RawMessage `json:"arguments"`
	}
	var cfg struct {
		NodeConfig struct {
			Activities [][]activityItem `json:"activities"`
		} `json:"node_config"`
	}
	if err := json.Unmarshal(n.Configuration, &cfg); err != nil {
		return nil
	}
	var out []activityParamBind
	for _, stage := range cfg.NodeConfig.Activities {
		for _, act := range stage {
			var binds []struct {
				Key   string `json:"key"`
				Ref   string `json:"ref"`
				Value any    `json:"value"`
			}
			if err := json.Unmarshal(act.Arguments, &binds); err != nil {
				continue
			}
			for _, b := range binds {
				ref := b.Ref
				if ref == "" {
					ref, _ = b.Value.(string)
				}
				if m := nodeParamRefPattern.FindStringSubmatch(strings.TrimSpace(ref)); m != nil {
					out = append(out, activityParamBind{ActivityOptionKey(act.ActNamespace, act.ActName), b.Key, m[1]})
				}
			}
		}
	}
	return out
}

func intersectOptions(a, b []string) []string {
	inB := make(map[string]bool, len(b))
	for _, s := range b {
		inB[s] = true
	}
	out := make([]string, 0, len(a))
	for _, s := range a {
		if inB[s] {
			out = append(out, s)
		}
	}
	return out
}

// ParamOptionViolation 一处不在可选值列表中的固定值
type ParamOptionViolation struct {
	InstanceID string
	Key        string
	Value      string
	// GroupKey、GroupName 编排里给这个参数选的组，没有选组时为空
	GroupKey  string
	GroupName string
}

// NodeParamOptions 各节点参数的可选值：节点 ID -> 参数 key -> 可选值 / 组
type NodeParamOptions struct {
	Options map[string]map[string][]string
	Groups  map[string]map[string][]OptionGroup
}

// allowed 某个参数允许的值：选了组时只能用这组的，没选组或该组已不可选时用全部可选值；选了组时一并返回组名。
func (o NodeParamOptions) allowed(nodeID, key, groupKey string) ([]string, string) {
	if groupKey != "" {
		for _, g := range o.Groups[nodeID][key] {
			if g.Key == groupKey {
				return g.Options, g.Name
			}
		}
	}
	return o.Options[nodeID][key], ""
}

// FindParamOptionViolations 找出编排里不在可选值列表中的固定值。
//   - instanceIDs 本链当前的节点实例，已移除实例残留的配置不检查
//   - nodeOptions 各节点参数的可选值，参数选了组时按该组检查
//   - 引用节点、调用传入的值运行时才知道，不检查；空值表示未配置，不检查
func FindParamOptionViolations(instanceIDs []string, overrides map[string]map[string]any, nodeOptions NodeParamOptions) []ParamOptionViolation {
	var out []ParamOptionViolation
	for _, instID := range instanceIDs {
		nodeID := instanceBaseID(instID)
		if len(nodeOptions.Options[nodeID]) == 0 {
			continue
		}
		for key, raw := range overrides[instID] {
			group := overrideOptionGroup(raw)
			opts, groupName := nodeOptions.allowed(nodeID, key, group)
			if len(opts) == 0 {
				continue
			}
			for _, value := range fixedOverrideValues(raw) {
				if !containsString(opts, value) {
					out = append(out, ParamOptionViolation{InstanceID: instID, Key: key, Value: value, GroupKey: group, GroupName: groupName})
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].InstanceID != out[j].InstanceID {
			return out[i].InstanceID < out[j].InstanceID
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// ExcludeSavedViolations 去掉本链上次保存时就已存在的值（同一节点定义、同一参数、同一组、同一值），
// 这些是设置可选值之前留下的，允许原样保存；savedOverrides 为上次保存的 node_param_overrides JSON。
func ExcludeSavedViolations(violations []ParamOptionViolation, savedOverrides string) []ParamOptionViolation {
	if len(violations) == 0 || savedOverrides == "" {
		return violations
	}
	var saved map[string]map[string]any
	if err := json.Unmarshal([]byte(savedOverrides), &saved); err != nil {
		return violations
	}
	type savedValue struct{ nodeID, key, group, value string }
	exists := make(map[savedValue]bool)
	for instID, params := range saved {
		for key, raw := range params {
			for _, value := range fixedOverrideValues(raw) {
				exists[savedValue{instanceBaseID(instID), key, overrideOptionGroup(raw), value}] = true
			}
		}
	}
	var out []ParamOptionViolation
	for _, v := range violations {
		if !exists[savedValue{instanceBaseID(v.InstanceID), v.Key, v.GroupKey, v.Value}] {
			out = append(out, v)
		}
	}
	return out
}

// ParamOptionViolationError 把不合规的值拼成可直接展示给用户的错误；没有不合规的值时返回 nil。
func ParamOptionViolationError(violations []ParamOptionViolation) error {
	if len(violations) == 0 {
		return nil
	}
	parts := make([]string, 0, len(violations))
	for _, v := range violations {
		part := fmt.Sprintf("节点 %s 的参数 %s 填了「%s」", v.InstanceID, v.Key, v.Value)
		if v.GroupName != "" {
			part += "，不属于所选的组「" + v.GroupName + "」"
		}
		parts = append(parts, part)
	}
	return fmt.Errorf("%w: %s，请从下拉列表里选择", ErrParamValueNotInOptions, strings.Join(parts, "；"))
}

// overrideOptionGroup 编排里给参数选的组（公共可选值 key），没有时返回空串
func overrideOptionGroup(raw any) string {
	m, _ := raw.(map[string]any)
	group, _ := m["options_group"].(string)
	return group
}

// fixedOverrideValues 取出参数覆盖项里的固定值；slice 可多选，返回数组里的每个元素，其它类型最多一个。
// 来源为引用节点 / 调用传入，或未填写时返回 nil。
// 旧数据的覆盖项直接是值，没有来源和类型，含 {{ 的按引用处理，能解析成数组的按 slice 处理。
func fixedOverrideValues(raw any) []string {
	typ := ""
	if m, ok := raw.(map[string]any); ok {
		src, _ := m["src"].(string)
		if src != "" && src != "fixed" && src != "value" {
			return nil
		}
		typ, _ = m["type"].(string)
		raw = m["value"]
	} else if strings.Contains(conv.String(raw), "{{") {
		return nil
	}
	if raw == nil {
		return nil
	}
	value := strings.TrimSpace(conv.String(raw))
	if typ == "" || typ == RootResponseTypeSlice {
		var items []any
		if json.Unmarshal([]byte(value), &items) == nil {
			return normalizeOptions(items)
		}
	}
	return normalizeOptions([]string{value})
}

// instanceBaseID 去掉节点实例 ID 的后缀：N000039__1x8k3 -> N000039
func instanceBaseID(instanceID string) string {
	base, _, _ := strings.Cut(instanceID, "__")
	return base
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// unwrapJSONString 兼容历史上把 JSON 数组以字符串形式存放的数据
func unwrapJSONString(raw json.RawMessage) []byte {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []byte(s)
	}
	return raw
}
