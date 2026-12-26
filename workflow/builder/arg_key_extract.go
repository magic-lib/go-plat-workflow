package builder

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/rulego/rulego/api/types"
)

// argKeyRe 匹配 {{arguments.<name>}} 形式的占位符，捕获中间的参数名 name。
// 适用于任意出现在普通文本中的 {{arguments.xxx}} 片段（非严格 JSON 场景）。
var argKeyRe = regexp.MustCompile(`\{\{arguments\.([^}]+)}}`)

// ExtractArgumentKeys 从字符串中提取所有 {{arguments.xxx}} 占位符中间的参数名（xxx），
// 返回去重后的参数名数组，保持首次出现顺序。
// 例如输入 "fdfdsfds{{arguments.N000036__70lic.mobile}}fdsfsdfsdf\n{{arguments.mobile}}"
// 返回 ["N000036__70lic.mobile", "mobile"]。
func ExtractArgumentKeys(s string) []string {
	matches := argKeyRe.FindAllStringSubmatch(s, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	keys := make([]string, 0, len(matches))
	for _, m := range matches {
		// m[1] 为括号捕获的参数名
		name := m[1]
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		keys = append(keys, name)
	}
	return keys
}

// CollectAllInputArguments 遍历节点集合，从每个节点 configuration 的 arguments / responses 数组的
// 元素 value 字段中，提取所有 {{arguments.xxx}} 引用的入参名（去重、按首次出现顺序返回）。
//
// 结构约定（节点配置第一层）：
//   - arguments：param.BindConfig 数组，元素形如 {"key":..., "value":..., "policy":...}
//   - responses：返回值定义数组（outputs 转换而来），元素形如 {"key":..., "value":..., ...}
//     两者的 value 均为字符串，可能包含 {{arguments.xxx}} 形式的入参引用。
//
// 仅提取 value 为字符串且含 {{arguments.}} 的项；非字符串值（固定字面量/引用路径）不会误判为入参。
func CollectAllInputArguments(nodes []*types.RuleNode) []string {
	return collectInputArguments(nodes, false)
}

// CollectRequiredInputArguments 与 CollectAllInputArguments 相同，但不含可不传的入参：
// 参数输入节点（custom/ParamInput）中配置了默认值的参数，调用方不传时使用默认值，不算必须传入。
func CollectRequiredInputArguments(nodes []*types.RuleNode) []string {
	return collectInputArguments(nodes, true)
}

func collectInputArguments(nodes []*types.RuleNode, onlyRequired bool) []string {
	seen := make(map[string]bool)
	keys := make([]string, 0)

	addFromValue := func(v any) {
		s, ok := v.(string)
		if !ok {
			return
		}
		for _, k := range ExtractArgumentKeys(s) {
			// 循环变量 {{arguments._loop.xxx}} 由循环节点每轮写入，不是调用方入参
			if k == common.LoopVarKey || strings.HasPrefix(k, common.LoopVarKey+".") {
				continue
			}
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	scanArray := func(arr any, skipKeys map[string]bool) {
		list, ok := arr.([]any)
		if !ok {
			return
		}
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if k, _ := m["key"].(string); skipKeys[k] {
				continue
			}
			addFromValue(m["value"])
		}
	}

	for _, node := range nodes {
		if node == nil {
			continue
		}
		var skipKeys map[string]bool
		// 参数输入节点、条件判断节点：配置了默认值的参数调用方可不传
		if onlyRequired && (node.Type == common.ParamInputNodeTypeName || node.Type == common.CondSwitchNodeTypeName) {
			skipKeys = paramInputDefaultKeys(node.Configuration[common.ParamInputConfigKey])
		}
		scanArray(node.Configuration["arguments"], skipKeys)
		scanArray(node.Configuration["responses"], nil)
	}
	return keys
}

// paramInputDefaultKeys 返回参数输入节点 input_params 中配置了默认值的参数名。
func paramInputDefaultKeys(raw any) map[string]bool {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	keys := make(map[string]bool, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		k, _ := m["key"].(string)
		v, _ := m["value"].(string)
		if k != "" && strings.TrimSpace(v) != "" {
			keys[k] = true
		}
	}
	return keys
}

// CollectInputArgumentTypes 返回各入参的类型（入参名 -> 类型）：取 value 整个就是 {{arguments.xxx}} 的节点参数上配置的类型。
// 以下情况不返回，由使用方按 string 处理：
//   - 没有配置类型，或只在公式、拼接文本里引用；
//   - 多个节点参数对同一入参配置的类型不一致；
//   - 参数输入节点、条件判断节点里配置了默认值的 bool / slice / map 参数：这几类空值转换后是 false / [] / {}，
//     提前转换会被当成调用方已传值，默认值不再生效。
func CollectInputArgumentTypes(nodes []*types.RuleNode) map[string]string {
	out := make(map[string]string)
	skip := make(map[string]bool)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		list, ok := node.Configuration["arguments"].([]any)
		if !ok {
			continue
		}
		var defaultKeys map[string]bool
		if node.Type == common.ParamInputNodeTypeName || node.Type == common.CondSwitchNodeTypeName {
			defaultKeys = paramInputDefaultKeys(node.Configuration[common.ParamInputConfigKey])
		}
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := m["type"].(string)
			if typ == "" || typ == "formula" {
				continue
			}
			name := wholeArgumentRef(m["value"])
			if name == "" {
				continue
			}
			key, _ := m["key"].(string)
			if defaultKeys[key] && (typ == "bool" || typ == "slice" || typ == "map") {
				skip[name] = true
			}
			if prev, has := out[name]; has && prev != typ {
				skip[name] = true
			}
			out[name] = typ
		}
	}
	for name := range skip {
		delete(out, name)
	}
	return out
}

// wholeArgumentRef 返回 value 引用的入参名；value 不是单独一个 {{arguments.xxx}}（含拼接文本、公式）时返回空。
func wholeArgumentRef(v any) string {
	value, _ := v.(string)
	value = strings.TrimSpace(value)
	match := argKeyRe.FindStringSubmatch(value)
	if match == nil || match[0] != value {
		return ""
	}
	return match[1]
}

// CollectInputArgumentDefs 返回各入参的定义（入参范围与顺序同 CollectAllInputArguments），格式同返回值定义：
//   - Label：直接引用该入参的节点参数的显示名（additionalInfo.node_param_labels），多个节点都有时取第一个，没有则用入参名；
//   - Type：见 CollectInputArgumentTypes，取不到的为 string。
func CollectInputArgumentDefs(nodes []*types.RuleNode) []workflow.RootResponseItem {
	labels := make(map[string]string)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		raw, _ := node.AdditionalInfo["node_param_labels"].(string)
		list, _ := node.Configuration["arguments"].([]any)
		nodeLabels := make(map[string]string)
		// 显示名只用于展示，解析失败时用入参名
		if raw == "" || json.Unmarshal([]byte(raw), &nodeLabels) != nil {
			continue
		}
		for _, item := range list {
			m, _ := item.(map[string]any)
			key, _ := m["key"].(string)
			if name := wholeArgumentRef(m["value"]); name != "" && labels[name] == "" {
				labels[name] = strings.TrimSpace(nodeLabels[key])
			}
		}
	}

	argTypes := CollectInputArgumentTypes(nodes)
	keys := CollectAllInputArguments(nodes)
	defs := make([]workflow.RootResponseItem, 0, len(keys))
	for _, k := range keys {
		def := workflow.RootResponseItem{Key: k, Label: labels[k], Type: argTypes[k]}
		if def.Label == "" {
			def.Label = k
		}
		if def.Type == "" {
			def.Type = "string"
		}
		defs = append(defs, def)
	}
	return defs
}
