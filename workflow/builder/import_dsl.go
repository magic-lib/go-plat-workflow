package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/activity"
	"github.com/rulego/rulego/api/types"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
)

// 参数来源在 node_param_overrides 里的取值，与编排页 common.js 的 PARAM_SRC_* 一致。
const (
	paramSrcFixed    = "fixed"
	paramSrcEntry    = "entry"
	paramSrcUpstream = "upstream"
)

// editorConfigKeys 编排时填写的配置：参数覆盖里的保留 key -> 组装后在 configuration 里的字段名。
var editorConfigKeys = map[string]string{
	common.RootChainCallTargetKey: common.RootChainCallConfigKey,
	common.ParamInputDefsKey:      common.ParamInputConfigKey,
	common.LoopConfigKey:          common.LoopConfigField,
}

// AssembleFromDSL 把粘贴的根链 DSL 组装成 draft 的新内容，不写库。只取流程内容，根链 ID、Chain Key、名称、描述沿用 draft。
// 节点和子链以本项目的定义为准，用到的不存在时返回 ErrInvalidDSL；diffs 为组装后和粘贴内容不一样的地方，供用户确认。
func (b *DSLBuilder) AssembleFromDSL(ctx context.Context, draft *workflow.RootChainDef, dsl string) (req *workflow.BuildRequest, def *workflow.RootChainDef, diffs []string, err error) {
	chain, err := parsePastedChain(dsl)
	if err != nil {
		return nil, nil, nil, err
	}
	req = &workflow.BuildRequest{
		Project: draft.Project, ChainID: draft.ChainID, ChainKey: draft.ChainKey, ChainName: draft.Name, Description: draft.Description,
		DebugMode: chain.RuleChain.DebugMode, FirstNodeIndex: chain.Metadata.FirstNodeIndex,
		NodeParamOverrides:  map[string]map[string]interface{}{},
		NodeSwitchOverrides: map[string]string{},
		NodeNameOverrides:   map[string]string{},
	}
	if len(chain.RuleChain.Configuration) > 0 {
		req.Configuration = json.RawMessage(conv.String(chain.RuleChain.Configuration))
	}
	var info struct {
		RootResponses      []workflow.RootResponseItem `json:"root_responses"`
		ExecTimeoutSeconds int                         `json:"exec_timeout_seconds"`
	}
	raw, err := json.Marshal(chain.RuleChain.AdditionalInfo)
	if err == nil {
		err = json.Unmarshal(raw, &info)
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: ruleChain.additionalInfo 格式不正确：%v", workflow.ErrInvalidDSL, err)
	}
	req.RootResponses, req.ExecTimeoutSeconds = info.RootResponses, info.ExecTimeoutSeconds
	for _, c := range chain.Metadata.Connections {
		req.Connections = append(req.Connections, workflow.ConnectionDef{FromID: c.FromId, ToID: c.ToId, Type: c.Type, Label: c.Label})
	}
	for _, n := range chain.Metadata.Nodes {
		if engine.IsSubChainNode(n) {
			req.SubChainIDs = append(req.SubChainIDs, n.Id)
		} else {
			req.NodeIDs = append(req.NodeIDs, n.Id)
		}
	}

	nodes, err := b.nodeStore.ListByIDs(ctx, req.Project, dedupBaseIDs(req.NodeIDs))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("query nodes: %w", err)
	}
	defByID := make(map[string]*workflow.NodeDef, len(nodes))
	for _, nd := range nodes {
		defByID[nd.NodeID] = nd
	}
	saved := map[string]map[string]interface{}{}
	if s := strings.TrimSpace(draft.NodeParamOverrides); s != "" {
		if err := json.Unmarshal([]byte(s), &saved); err != nil {
			return nil, nil, nil, fmt.Errorf("parse draft node_param_overrides: %w", err)
		}
	}
	for _, n := range chain.Metadata.Nodes {
		nd := defByID[instanceBaseID(n.Id)]
		if engine.IsSubChainNode(n) {
			nd = nil
		}
		overrides, err := overridesFromNode(n, nd, saved[n.Id])
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%w: 节点 %s 的参数格式不正确：%v", workflow.ErrInvalidDSL, n.Id, err)
		}
		if len(overrides) > 0 {
			req.NodeParamOverrides[n.Id] = overrides
		}
		if sw := nodeSwitchCondition(n.Configuration); sw != "" && sw != definitionSwitch(nd) {
			req.NodeSwitchOverrides[n.Id] = sw
		}
		if name := strings.TrimSpace(n.Name); name != "" && (nd == nil || name != nd.Name) {
			req.NodeNameOverrides[n.Id] = name
		}
	}

	subIDs := withLoopBodySubChainIDs(dedupBaseIDs(req.SubChainIDs), req.NodeParamOverrides, nodes)
	subChains, err := b.subChainStore.ListByIDs(ctx, req.Project, subIDs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("query sub chains: %w", err)
	}
	var missing []string
	for _, id := range dedupBaseIDs(req.NodeIDs) {
		if defByID[id] == nil {
			missing = append(missing, "节点 "+id)
		}
	}
	for _, id := range subIDs {
		if !slices.ContainsFunc(subChains, func(sc *workflow.SubChainDef) bool { return sc.ChainID == id }) {
			missing = append(missing, "子链 "+id)
		}
	}
	if len(missing) > 0 {
		return nil, nil, nil, fmt.Errorf("%w: 项目 %s 里没有以下内容（或已停用）：%s", workflow.ErrInvalidDSL, req.Project, strings.Join(missing, "、"))
	}

	// DSL 里没有参数区收起状态和节点 Mock，实例还在的沿用当前草稿的
	if s := strings.TrimSpace(draft.NodeCollapseOverrides); s != "" {
		if err := json.Unmarshal([]byte(s), &req.NodeCollapseOverrides); err != nil {
			return nil, nil, nil, fmt.Errorf("parse draft node_collapse_overrides: %w", err)
		}
	}
	if s := strings.TrimSpace(draft.NodeMockOverrides); s != "" {
		if err := json.Unmarshal([]byte(s), &req.NodeMockOverrides); err != nil {
			return nil, nil, nil, fmt.Errorf("parse draft node_mock_overrides: %w", err)
		}
	}
	if def, err = b.Assemble(ctx, req); err != nil {
		return nil, nil, nil, err
	}
	built := &types.RuleChain{}
	if err := json.Unmarshal([]byte(def.DSLJSON), built); err != nil {
		return nil, nil, nil, fmt.Errorf("parse assembled dsl: %w", err)
	}
	return req, def, chainDifferences(chain, built, draft), nil
}

// parsePastedChain 解析并检查粘贴的 DSL：JSON 格式、节点编号、连线两端。
func parsePastedChain(dsl string) (*types.RuleChain, error) {
	chain := &types.RuleChain{}
	if err := json.Unmarshal([]byte(dsl), chain); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			line := strings.Count(dsl[:min(int(syn.Offset), len(dsl))], "\n") + 1
			return nil, fmt.Errorf("%w: JSON 格式不正确，第 %d 行：%v", workflow.ErrInvalidDSL, line, err)
		}
		return nil, fmt.Errorf("%w: 不是根链 DSL：%v", workflow.ErrInvalidDSL, err)
	}
	if len(chain.Metadata.Nodes) == 0 {
		return nil, fmt.Errorf("%w: metadata.nodes 里没有节点", workflow.ErrInvalidDSL)
	}
	ids := make(map[string]bool, len(chain.Metadata.Nodes))
	for i, n := range chain.Metadata.Nodes {
		if n == nil || n.Id == "" || n.Id != strings.TrimSpace(n.Id) || strings.Contains(n.Id, ",") {
			return nil, fmt.Errorf("%w: 第 %d 个节点没有 id 或 id 不正确", workflow.ErrInvalidDSL, i+1)
		}
		if ids[n.Id] {
			return nil, fmt.Errorf("%w: 节点 id %s 重复", workflow.ErrInvalidDSL, n.Id)
		}
		ids[n.Id] = true
		if ref := conv.String(n.Configuration["ruleChainId"]); engine.IsSubChainNode(n) && ref != "" {
			if sub := ref[strings.LastIndex(ref, ":")+1:]; sub != instanceBaseID(n.Id) {
				return nil, fmt.Errorf("%w: 子链节点 %s 引用的是子链 %s，两者编号不一致", workflow.ErrInvalidDSL, n.Id, sub)
			}
		}
	}
	for _, c := range chain.Metadata.Connections {
		if !ids[c.FromId] || !ids[c.ToId] {
			return nil, fmt.Errorf("%w: 连线 %s → %s 的节点不存在", workflow.ErrInvalidDSL, c.FromId, c.ToId)
		}
	}
	return chain, nil
}

type dslArgument struct {
	Key    string `json:"key"`
	Value  any    `json:"value"`
	Type   string `json:"type"`
	Policy string `json:"policy"`
}

func nodeArguments(n *types.RuleNode) ([]dslArgument, error) {
	var args []dslArgument
	if raw := n.Configuration[activity.Arguments]; raw != nil {
		return args, json.Unmarshal([]byte(conv.String(raw)), &args)
	}
	return args, nil
}

// overridesFromNode 从 DSL 节点还原编排页的参数配置（node_param_overrides 里一个实例的内容）。
// nd 为本项目的节点定义（子链节点为 nil），saved 为当前草稿里同一实例的参数配置：值没变的整项沿用，保留 DSL 里没有的可选值分组等信息。
func overridesFromNode(n *types.RuleNode, nd *workflow.NodeDef, saved map[string]interface{}) (map[string]interface{}, error) {
	args, err := nodeArguments(n)
	if err != nil {
		return nil, err
	}
	defArgs, defConfig := map[string]dslArgument{}, map[string]any{}
	if nd != nil {
		var list []dslArgument
		if len(nd.Params) > 0 && json.Unmarshal(nd.Params, &list) == nil {
			for _, a := range list {
				defArgs[a.Key] = a
			}
		}
		if len(nd.Configuration) > 0 {
			_ = json.Unmarshal(nd.Configuration, &defConfig)
		}
	}
	private := privateParamKeys(n)
	out := map[string]interface{}{}
	for _, a := range args {
		value := conv.String(a.Value)
		if a.Key == "" || strings.TrimSpace(value) == "" {
			continue
		}
		if d, ok := defArgs[a.Key]; ok && d.Policy == a.Policy && conv.String(d.Value) == value {
			continue // 编排时没有配置，用的是节点定义的默认值
		}
		if old := paramEntryOf(saved[a.Key]); old.value == strings.TrimSpace(value) {
			out[a.Key] = saved[a.Key]
			continue
		}
		src, isPrivate := paramSrcFixed, false
		switch {
		case editorConfigKeys[a.Key] != "":
		case strings.HasPrefix(value, "{{steps."):
			src = paramSrcUpstream
		case strings.HasPrefix(value, "{{arguments."):
			src = paramSrcEntry
			isPrivate = slices.Contains(private, a.Key) || strings.HasPrefix(value, "{{arguments."+n.Id+".")
		}
		switch a.Value.(type) {
		case map[string]any, []any:
			a.Value = value // 编排页只能编辑文本
		}
		out[a.Key] = map[string]any{"src": src, "value": a.Value, "type": a.Type, "private": isPrivate}
	}
	for key, field := range editorConfigKeys {
		v := n.Configuration[field]
		if nd == nil || out[key] != nil || v == nil || conv.String(v) == "" {
			continue
		}
		// 节点定义里固定的配置以定义为准，不写到实例上
		switch field {
		case common.RootChainCallConfigKey:
			if conv.String(defConfig[field]) != "" {
				continue
			}
		case common.LoopConfigField:
			if isDefLoopConfig(defConfig[field]) {
				continue
			}
			if loop, ok := v.(map[string]any); ok {
				delete(loop, "body_target") // 组装时按本项目的子链重新生成
			}
		default:
			if sameContent(conv.String(defConfig[field]), conv.String(v)) {
				continue
			}
		}
		if old := paramEntryOf(saved[key]); old.value == conv.String(v) || sameContent(old.value, conv.String(v)) {
			out[key] = saved[key]
			continue
		}
		out[key] = map[string]any{"src": paramSrcFixed, "value": conv.String(v), "private": false}
	}
	return out, nil
}

func definitionSwitch(nd *workflow.NodeDef) string {
	var cfg types.Configuration
	if nd == nil || json.Unmarshal(nd.Configuration, &cfg) != nil {
		return ""
	}
	return nodeSwitchCondition(cfg)
}

// chainDifferences 列出按本项目定义组装后，和粘贴内容不一样的地方。节点定义后来新增的参数用默认值补上，不算差异。
func chainDifferences(pasted, built *types.RuleChain, draft *workflow.RootChainDef) []string {
	var diffs []string
	builtByID := make(map[string]*types.RuleNode, len(built.Metadata.Nodes))
	for _, n := range built.Metadata.Nodes {
		builtByID[n.Id] = n
	}
	for _, n := range pasted.Metadata.Nodes {
		b := builtByID[n.Id]
		if b == nil || engine.IsSubChainNode(n) {
			continue
		}
		var parts []string
		if b.Type != n.Type {
			parts = append(parts, fmt.Sprintf("类型 %s → %s", n.Type, b.Type))
		}
		if keys := changedArguments(n, b); len(keys) > 0 {
			parts = append(parts, "参数 "+strings.Join(keys, "、"))
		}
		if !sameContent(definitionConfig(n), definitionConfig(b)) {
			parts = append(parts, "节点配置")
		}
		if len(parts) > 0 {
			diffs = append(diffs, fmt.Sprintf("%s %s：%s", n.Id, b.Name, strings.Join(parts, "；")))
		}
	}
	// 旧版页面复制的 DSL 不带返回值定义，直接保存会把草稿里的清空
	if _, ok := pasted.RuleChain.AdditionalInfo[rootResponsesDSLKey]; !ok {
		var items []workflow.RootResponseItem
		if json.Unmarshal([]byte(draft.RootResponses), &items) == nil && len(items) > 0 {
			diffs = append(diffs, fmt.Sprintf("粘贴的 DSL 没有返回值定义，当前草稿的 %d 个返回值会被去掉", len(items)))
		}
	}
	return diffs
}

func changedArguments(pasted, built *types.RuleNode) []string {
	args, _ := nodeArguments(pasted)
	builtArgs, _ := nodeArguments(built)
	values := make(map[string]string, len(builtArgs))
	for _, a := range builtArgs {
		values[a.Key] = strings.TrimSpace(conv.String(a.Value))
	}
	var keys []string
	for _, a := range args {
		if v, ok := values[a.Key]; editorConfigKeys[a.Key] == "" && (!ok || v != strings.TrimSpace(conv.String(a.Value))) {
			keys = append(keys, a.Key)
		}
	}
	return keys
}

// definitionConfig 节点 configuration 里由节点定义决定的部分，返回值按 key 排序便于比较。
func definitionConfig(n *types.RuleNode) string {
	cfg := map[string]any{}
	for k, v := range n.Configuration {
		cfg[k] = v
	}
	delete(cfg, activity.Arguments)
	if loop, ok := cfg[common.LoopConfigField].(map[string]any); ok {
		delete(loop, "body_target")
	}
	// 旧版页面复制的 DSL 把这几项写在 arguments 的保留 key 里
	if args, err := nodeArguments(n); err == nil {
		for _, a := range args {
			if field := editorConfigKeys[a.Key]; field != "" {
				cfg[field] = a.Value
			}
		}
	}
	for _, field := range editorConfigKeys {
		if s, ok := cfg[field].(string); ok {
			var v any
			if json.Unmarshal([]byte(s), &v) == nil {
				cfg[field] = v
			}
		}
	}
	if list, err := toAnySlice(cfg[activity.Responses]); err == nil && len(list) > 0 {
		slices.SortStableFunc(list, func(a, b any) int { return strings.Compare(argumentKey(a), argumentKey(b)) })
		cfg[activity.Responses] = list
	}
	return conv.String(cfg)
}

// sameContent 比较两段 JSON 内容，忽略 key 顺序和空字段；cond.IsSameJson 会把差异打印到标准输出，这里不用。
func sameContent(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(dropEmpty(x), dropEmpty(y))
}

// dropEmpty 去掉空字符串、null、空对象和空数组：没有某个字段和字段为空是一回事，不算差异。
func dropEmpty(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, item := range t {
			if t[k] = dropEmpty(item); t[k] == nil {
				delete(t, k)
			}
		}
		if len(t) == 0 {
			return nil
		}
	case []any:
		if len(t) == 0 {
			return nil
		}
		for i := range t {
			t[i] = dropEmpty(t[i])
		}
	case string:
		if t == "" {
			return nil
		}
	}
	return v
}
