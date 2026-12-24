package builder

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/activity"
	"github.com/rulego/rulego/api/types"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
)

// 编辑发布版本：新版本以来源版本的快照为底，没改的节点和子链沿用快照内容，只有改过的配置和新加的节点取最新定义，
// 避免顺带引入用户没改过的节点定义、子链变更。

const nodePrivateParamsKey = "node_private_params"

// parseReleaseChain 解析发布快照的 DSL。
func parseReleaseChain(base *workflow.RootChainReleaseDef) (*types.RuleChain, error) {
	chain := &types.RuleChain{}
	if err := json.Unmarshal([]byte(base.DSLJSON), chain); err != nil {
		return nil, fmt.Errorf("parse release v%s dsl: %w", base.Version, err)
	}
	return chain, nil
}

// ReleaseOverrides 从发布快照的 DSL 还原每个节点实例的路由条件和名称，供编排页回显
// （快照没有单独保存这两项，返回的是当时实际生效的值，与节点定义现在的值无关）。
func ReleaseOverrides(base *workflow.RootChainReleaseDef) (switches, names map[string]string, err error) {
	chain, err := parseReleaseChain(base)
	if err != nil {
		return nil, nil, err
	}
	switches, names = map[string]string{}, map[string]string{}
	for _, n := range chain.Metadata.Nodes {
		if n == nil {
			continue
		}
		names[n.Id] = n.Name
		if sw := nodeSwitchCondition(n.Configuration); sw != "" {
			switches[n.Id] = sw
		}
	}
	return switches, names, nil
}

func nodeSwitchCondition(cfg types.Configuration) string {
	nc, _ := cfg["node_config"].(map[string]any)
	sw, _ := nc["switch_condition"].(string)
	return strings.TrimSpace(sw)
}

// keepReleaseChainOptions 抹平编排页提交时的格式差异，避免没改也被当成修改：
// 连线页面会重新排序，来源版本已有的保持原顺序，新加的排在后面；来源版本没配置最长执行时间时，提交的默认值按未配置处理。
func keepReleaseChainOptions(req *workflow.BuildRequest, base *types.RuleChain) {
	order := make(map[workflow.ConnectionDef]int, len(base.Metadata.Connections))
	for i, c := range base.Metadata.Connections {
		order[workflow.ConnectionDef{FromID: c.FromId, ToID: c.ToId, Type: c.Type}] = i
	}
	pos := func(c workflow.ConnectionDef) int {
		if i, ok := order[workflow.ConnectionDef{FromID: c.FromID, ToID: c.ToID, Type: c.Type}]; ok {
			return i
		}
		return len(order)
	}
	req.Connections = slices.Clone(req.Connections)
	slices.SortStableFunc(req.Connections, func(a, b workflow.ConnectionDef) int { return cmp.Compare(pos(a), pos(b)) })

	if _, ok := base.RuleChain.AdditionalInfo[workflow.ChainExecTimeoutDSLKey]; !ok && req.ExecTimeoutSeconds == workflow.DefaultChainExecTimeoutSeconds {
		req.ExecTimeoutSeconds = 0
	}
}

// useReleaseSubChains 把 subChains 里来源快照已嵌入的子链换成快照当时的内容；子链已被删除时用快照内容补上。
func useReleaseSubChains(subChains []*workflow.SubChainDef, wantIDs []string, base *types.RuleChain) ([]*workflow.SubChainDef, error) {
	store, _ := base.RuleChain.AdditionalInfo[engine.EmbeddedSubChainsKey].(map[string]interface{})
	snapshot := make(map[string]string, len(store))
	names := make(map[string]string, len(store))
	for id, doc := range store {
		b, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("marshal embedded sub chain %s: %w", id, err)
		}
		baseID := engine.EmbeddedSubChainBaseID(id)
		snapshot[baseID] = string(b)
		if m, ok := doc.(map[string]interface{}); ok {
			if rc, ok := m["ruleChain"].(map[string]interface{}); ok {
				names[baseID] = conv.String(rc["name"])
			}
		}
	}
	out := make([]*workflow.SubChainDef, 0, len(wantIDs))
	seen := make(map[string]bool, len(wantIDs))
	for _, sc := range subChains {
		seen[sc.ChainID] = true
		if dsl, ok := snapshot[sc.ChainID]; ok {
			cp := *sc
			cp.DSLJSON = dsl
			sc = &cp
		}
		out = append(out, sc)
	}
	for _, id := range wantIDs {
		if dsl, ok := snapshot[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, &workflow.SubChainDef{ChainID: id, Name: names[id], DSLJSON: dsl})
		}
	}
	return out, nil
}

// useReleaseNodes 用来源快照里的节点替换按最新定义生成的节点，保持 node_ids + sub_chain_ids 的顺序。
// 定义已被删除的节点（built 里没有）只要快照里有就保留。
func useReleaseNodes(chain *types.RuleChain, req *workflow.BuildRequest, base *types.RuleChain, nodeDefs []*workflow.NodeDef) error {
	baseOverrides, err := releaseParamOverrides(req.BaseRelease)
	if err != nil {
		return err
	}
	baseByID := make(map[string]*types.RuleNode, len(base.Metadata.Nodes))
	for _, n := range base.Metadata.Nodes {
		if n != nil {
			baseByID[n.Id] = n
		}
	}
	builtByID := make(map[string]*types.RuleNode, len(chain.Metadata.Nodes))
	for _, n := range chain.Metadata.Nodes {
		builtByID[n.Id] = n
	}
	defaults := nodeDefaultsByID(nodeDefs)

	ids := append(append(make([]string, 0, len(req.NodeIDs)+len(req.SubChainIDs)), req.NodeIDs...), req.SubChainIDs...)
	nodes := make([]*types.RuleNode, 0, len(ids))
	for _, id := range ids {
		built, snap := builtByID[id], baseByID[id]
		switch {
		case snap == nil && built == nil:
			continue
		case snap == nil:
			nodes = append(nodes, built)
			continue
		}
		if built == nil {
			// 定义已删除：编排页没有参数可改，内容保持快照原样
			applyNodeNameAndSwitch(snap, req.NodeNameOverrides[id], req.NodeSwitchOverrides[id])
			nodes = append(nodes, snap)
			continue
		}
		changed := changedParamKeys(baseOverrides[id], req.NodeParamOverrides[id], defaults[instanceBaseID(id)], built.Type == common.ActivityNodeTypeName)
		if len(changed) > 0 {
			if built.Type != common.ActivityNodeTypeName || snap.Type != built.Type {
				// 这几类节点（条件判断、循环、调用根链、返回值、子链等）的配置由参数生成，改过就整体按新配置
				nodes = append(nodes, built)
				continue
			}
			if err := mergeChangedArguments(snap, built, changed); err != nil {
				return fmt.Errorf("merge arguments of node %s: %w", id, err)
			}
		}
		useBuiltSubChainTarget(snap, built)
		sw := nodeSwitchCondition(built.Configuration)
		if strings.TrimSpace(req.NodeSwitchOverrides[id]) == "" && nodeSwitchCondition(snap.Configuration) == "" {
			// 来源版本和本次提交都没有路由条件：不带入节点定义后来加上的条件
			sw = ""
		}
		applyNodeNameAndSwitch(snap, req.NodeNameOverrides[id], sw)
		nodes = append(nodes, snap)
	}
	chain.Metadata.Nodes = nodes
	return nil
}

func releaseParamOverrides(base *workflow.RootChainReleaseDef) (map[string]map[string]interface{}, error) {
	out := map[string]map[string]interface{}{}
	if s := strings.TrimSpace(base.NodeParamOverrides); s != "" {
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			return nil, fmt.Errorf("parse release node_param_overrides: %w", err)
		}
	}
	return out, nil
}

func instanceBaseID(id string) string { return parseInstanceRefs([]string{id})[0].baseId }

func nodeDefaultsByID(nodeDefs []*workflow.NodeDef) map[string]map[string]string {
	out := make(map[string]map[string]string, len(nodeDefs))
	for _, nd := range nodeDefs {
		out[nd.NodeID] = nodeParamDefaults(nd)
	}
	return out
}

// keepReleaseParamOverrides 让保存的参数配置与沿用快照的节点一致：overrides 已按最新节点定义增删过参数，
// 这里补回定义里已删除、但快照节点仍在用的参数，去掉定义后来新增、快照节点没有的默认参数。
func keepReleaseParamOverrides(overrides map[string]map[string]interface{}, req *workflow.BuildRequest, nodeDefs []*workflow.NodeDef) error {
	baseOverrides, err := releaseParamOverrides(req.BaseRelease)
	if err != nil {
		return err
	}
	defaults := nodeDefaultsByID(nodeDefs)
	activityNodes := make(map[string]bool, len(nodeDefs))
	for _, nd := range nodeDefs {
		activityNodes[nd.NodeID] = nd.Type == common.ActivityNodeTypeName
	}
	for _, id := range req.NodeIDs {
		old, had := baseOverrides[id]
		if !had {
			continue
		}
		baseID := instanceBaseID(id)
		defs, exists := defaults[baseID]
		if !exists {
			overrides[id] = old
			continue
		}
		if !activityNodes[baseID] || len(defs) == 0 {
			continue
		}
		if overrides[id] == nil {
			overrides[id] = map[string]interface{}{}
		}
		for k, v := range old {
			if _, ok := defs[k]; !ok {
				overrides[id][k] = v
			}
		}
		changed := changedParamKeys(old, req.NodeParamOverrides[id], defs, true)
		for k := range overrides[id] {
			if _, ok := old[k]; !ok && !changed[k] {
				delete(overrides[id], k)
			}
		}
	}
	return nil
}

// useBuiltSubChainTarget 子链引用以本次嵌入的子链 ID 为准，保证一定能在本链 DSL 里找到。
func useBuiltSubChainTarget(snap, built *types.RuleNode) {
	if t, ok := built.Configuration["targetId"]; ok && engine.IsSubChainNode(snap) {
		snap.Configuration["targetId"] = t
	}
	if snap.Type != common.LoopNodeTypeName {
		return
	}
	snapLoop, _ := snap.Configuration[common.LoopConfigField].(map[string]any)
	builtLoop, _ := built.Configuration[common.LoopConfigField].(map[string]any)
	if t, ok := builtLoop["body_target"]; ok && snapLoop != nil && conv.String(snapLoop["body_id"]) == conv.String(builtLoop["body_id"]) {
		snapLoop["body_target"] = t
	}
}

func applyNodeNameAndSwitch(n *types.RuleNode, name, sw string) {
	if name = strings.TrimSpace(name); name != "" {
		n.Name = name
	}
	sw = strings.TrimSpace(sw)
	if nodeSwitchCondition(n.Configuration) == sw {
		return
	}
	nc, _ := n.Configuration["node_config"].(map[string]any)
	if nc == nil {
		nc = map[string]any{}
	}
	nc["switch_condition"] = sw
	n.Configuration["node_config"] = nc
}

// mergeChangedArguments 只把改过的参数从按最新定义生成的节点换进快照节点，其余参数和配置不动。
func mergeChangedArguments(snap, built *types.RuleNode, changed map[string]bool) error {
	builtList, err := toAnySlice(built.Configuration[activity.Arguments])
	if err != nil {
		return err
	}
	list, err := toAnySlice(snap.Configuration[activity.Arguments])
	if err != nil {
		return err
	}
	builtArgs := make(map[string]any, len(builtList))
	for _, b := range builtList {
		builtArgs[argumentKey(b)] = b
	}
	args := make([]any, 0, len(builtArgs))
	done := make(map[string]bool, len(changed))
	for _, a := range list {
		key := argumentKey(a)
		if changed[key] {
			done[key] = true
			// 最新定义已没有这个参数时 builtArgs 里取不到：保留快照的值
			if b, ok := builtArgs[key]; ok {
				a = b
			}
		}
		args = append(args, a)
	}
	for _, b := range builtList {
		if key := argumentKey(b); changed[key] && !done[key] {
			args = append(args, b)
		}
	}
	snap.Configuration[activity.Arguments] = args

	// 改过的参数私有标志取新的，其余保持快照
	var private []string
	for _, k := range privateParamKeys(snap) {
		if !changed[k] {
			private = append(private, k)
		}
	}
	for _, k := range privateParamKeys(built) {
		if changed[k] {
			private = append(private, k)
		}
	}
	delete(snap.AdditionalInfo, nodePrivateParamsKey)
	if len(private) > 0 {
		if snap.AdditionalInfo == nil {
			snap.AdditionalInfo = map[string]interface{}{}
		}
		snap.AdditionalInfo[nodePrivateParamsKey] = conv.String(private)
	}
	return nil
}

func privateParamKeys(n *types.RuleNode) []string {
	var keys []string
	s, _ := n.AdditionalInfo[nodePrivateParamsKey].(string)
	if s == "" || json.Unmarshal([]byte(s), &keys) != nil {
		return nil
	}
	return keys
}

// changedParamKeys 比较来源版本与本次提交的参数配置，返回改过的参数。
// 空值等同于没配置；节点定义后来新增的参数，提交的只是默认值时不算修改；
// byDefinition（参数全部来自节点定义的 Activity 节点）时，定义里已删除的参数编排页不再显示，没提交也不算修改。
func changedParamKeys(base, now map[string]interface{}, defaults map[string]string, byDefinition bool) map[string]bool {
	changed := map[string]bool{}
	for k, v := range now {
		nv := paramEntryOf(v)
		if nv.value == "" {
			continue
		}
		old, had := base[k]
		if !had || paramEntryOf(old).value == "" {
			if d, ok := defaults[k]; ok && d == nv.value {
				continue
			}
			changed[k] = true
			continue
		}
		if paramEntryOf(old) != nv {
			changed[k] = true
		}
	}
	for k, v := range base {
		if paramEntryOf(v).value == "" {
			continue
		}
		if _, ok := defaults[k]; !ok && byDefinition && len(defaults) > 0 {
			continue
		}
		if n, ok := now[k]; !ok || paramEntryOf(n).value == "" {
			changed[k] = true
		}
	}
	return changed
}

type paramEntry struct {
	src, value string
	private    bool
	// typ、label、required 只有返回值节点的参数带 key 字段时才比较：它没有节点定义，这几项由返回值定义决定
	typ, label string
	required   bool
}

func paramEntryOf(v any) paramEntry {
	m, ok := v.(map[string]any)
	if !ok {
		return paramEntry{src: "fixed", value: strings.TrimSpace(conv.String(v))}
	}
	e := paramEntry{value: strings.TrimSpace(conv.String(m["value"]))}
	e.src, _ = m["src"].(string)
	if e.src == "" {
		e.src = "fixed"
	}
	e.private, _ = m["private"].(bool)
	if _, ok := m["key"]; ok {
		e.typ, _ = m["type"].(string)
		e.label, _ = m["label"].(string)
		e.required, _ = m["required"].(bool)
	}
	return e
}

func nodeParamDefaults(nd *workflow.NodeDef) map[string]string {
	var params []struct {
		Key   string `json:"key"`
		Value any    `json:"value"`
	}
	out := map[string]string{}
	if len(nd.Params) == 0 || json.Unmarshal(nd.Params, &params) != nil {
		return out
	}
	for _, p := range params {
		out[p.Key] = strings.TrimSpace(conv.String(p.Value))
	}
	return out
}

// toAnySlice 统一成 JSON 通用结构：快照里是 []any，新生成的是 []*param.BindConfig。
func toAnySlice(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out []any
	return out, json.Unmarshal(b, &out)
}

func argumentKey(a any) string {
	m, _ := a.(map[string]any)
	k, _ := m["key"].(string)
	return k
}
