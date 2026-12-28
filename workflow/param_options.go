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

// ResolveActivityParamOptions 同 ActivityParamOptions，并把引用公共可选值（options_ref）的参数换成 sets 里的列表。
// sets 为公共可选值 key -> 可选值；引用的公共可选值不存在时不限制。
func ResolveActivityParamOptions(arguments json.RawMessage, sets map[string][]string) map[string][]string {
	var out map[string][]string
	for _, it := range parseActivityOptionItems(arguments) {
		if it.Key == "" {
			continue
		}
		opts := sets[strings.TrimSpace(it.OptionsRef)]
		if strings.TrimSpace(it.OptionsRef) == "" {
			opts = normalizeOptions(it.Options)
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
	if n == nil || len(activityOptions) == 0 || len(n.Configuration) == 0 {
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
	resolved := make(map[string][]string)
	for _, stage := range cfg.NodeConfig.Activities {
		for _, act := range stage {
			options := activityOptions[ActivityOptionKey(act.ActNamespace, act.ActName)]
			if len(options) == 0 {
				continue
			}
			var binds []struct {
				Key   string `json:"key"`
				Ref   string `json:"ref"`
				Value any    `json:"value"`
			}
			if err := json.Unmarshal(act.Arguments, &binds); err != nil {
				continue
			}
			for _, b := range binds {
				opts := options[b.Key]
				if len(opts) == 0 {
					continue
				}
				ref := b.Ref
				if ref == "" {
					ref, _ = b.Value.(string)
				}
				m := nodeParamRefPattern.FindStringSubmatch(strings.TrimSpace(ref))
				if m == nil {
					continue
				}
				if prev, ok := resolved[m[1]]; ok {
					opts = intersectOptions(prev, opts)
				}
				resolved[m[1]] = opts
			}
		}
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
}

// FindParamOptionViolations 找出编排里不在可选值列表中的固定值。
//   - instanceIDs 本链当前的节点实例，已移除实例残留的配置不检查
//   - nodeOptions 节点 ID -> 参数 key -> 可选值
//   - 引用节点、调用传入的值运行时才知道，不检查；空值表示未配置，不检查
func FindParamOptionViolations(instanceIDs []string, overrides map[string]map[string]any, nodeOptions map[string]map[string][]string) []ParamOptionViolation {
	var out []ParamOptionViolation
	for _, instID := range instanceIDs {
		options := nodeOptions[instanceBaseID(instID)]
		if len(options) == 0 {
			continue
		}
		for key, raw := range overrides[instID] {
			opts := options[key]
			value, fixed := fixedOverrideValue(raw)
			if len(opts) == 0 || !fixed || value == "" || containsString(opts, value) {
				continue
			}
			out = append(out, ParamOptionViolation{InstanceID: instID, Key: key, Value: value})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].InstanceID != out[j].InstanceID {
			return out[i].InstanceID < out[j].InstanceID
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// ExcludeSavedViolations 去掉本链上次保存时就已存在的值（同一节点定义、同一参数、同一值），
// 这些是设置可选值之前留下的，允许原样保存；savedOverrides 为上次保存的 node_param_overrides JSON。
func ExcludeSavedViolations(violations []ParamOptionViolation, savedOverrides string) []ParamOptionViolation {
	if len(violations) == 0 || savedOverrides == "" {
		return violations
	}
	var saved map[string]map[string]any
	if err := json.Unmarshal([]byte(savedOverrides), &saved); err != nil {
		return violations
	}
	type savedValue struct{ nodeID, key, value string }
	exists := make(map[savedValue]bool)
	for instID, params := range saved {
		for key, raw := range params {
			if value, fixed := fixedOverrideValue(raw); fixed {
				exists[savedValue{instanceBaseID(instID), key, value}] = true
			}
		}
	}
	var out []ParamOptionViolation
	for _, v := range violations {
		if !exists[savedValue{instanceBaseID(v.InstanceID), v.Key, v.Value}] {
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
		parts = append(parts, fmt.Sprintf("节点 %s 的参数 %s 填了「%s」", v.InstanceID, v.Key, v.Value))
	}
	return fmt.Errorf("%w: %s，请从下拉列表里选择", ErrParamValueNotInOptions, strings.Join(parts, "；"))
}

// fixedOverrideValue 取出参数覆盖项里的固定值。来源为引用节点 / 调用传入时 fixed 为 false。
// 旧数据的覆盖项直接是值，没有来源，含 {{ 的按引用处理。
func fixedOverrideValue(raw any) (value string, fixed bool) {
	if raw == nil {
		return "", false
	}
	m, ok := raw.(map[string]any)
	if !ok {
		value = strings.TrimSpace(conv.String(raw))
		return value, !strings.Contains(value, "{{")
	}
	src, _ := m["src"].(string)
	if src != "" && src != "fixed" && src != "value" {
		return "", false
	}
	if m["value"] == nil {
		return "", true
	}
	return strings.TrimSpace(conv.String(m["value"])), true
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
