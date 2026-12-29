package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/activity"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/rulego/rulego/api/types"

	param "github.com/magic-lib/go-plat-utils/utils/httputil/param"
	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	confPackage "github.com/magic-lib/go-plat-workflow/workflow/config"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
)

// DSLBuilder 规则链 DSL 组装器，实现 workflow.DSLBuilder 接口。
type DSLBuilder struct {
	nodeStore      workflow.NodeStore
	subChainStore  workflow.SubChainStore
	rootChainStore workflow.RootChainStore
	// beforeSaveRoot 根链组装完成、写库之前的校验，返回错误则不保存；未设置时不校验
	beforeSaveRoot func(ctx context.Context, def *workflow.RootChainDef) error
}

// NewDSLBuilder 创建 DSL 组装器实例。
func NewDSLBuilder(nodeStore workflow.NodeStore, subChainStore workflow.SubChainStore, rootChainStore workflow.RootChainStore) *DSLBuilder {
	return &DSLBuilder{
		nodeStore:      nodeStore,
		subChainStore:  subChainStore,
		rootChainStore: rootChainStore,
	}
}

// SetBeforeSaveRoot 设置根链写库前的校验，错误会原样返回给调用方。
func (b *DSLBuilder) SetBeforeSaveRoot(check func(ctx context.Context, def *workflow.RootChainDef) error) {
	b.beforeSaveRoot = check
}

// Build 根据 BuildRequest 组装生成 RootChainDSL JSON。
// 流程：
//  1. 从 NodeStore 查询指定项目下的所有引用节点
//  2. 从 SubChainStore 查询指定项目下的所有引用子链
//  3. 构建 metadata.nodes 数组
//  4. 处理子链的节点合并（ID 加前缀防冲突）
//  5. 构建 metadata.connections 数组
//  6. 序列化为合法 rulego JSON 并存入数据库
func (b *DSLBuilder) Build(ctx context.Context, req *workflow.BuildRequest) (*workflow.RootChainDef, error) {
	def, err := b.Assemble(ctx, req)
	if err != nil {
		return nil, err
	}
	if b.beforeSaveRoot != nil {
		if err := b.beforeSaveRoot(ctx, def); err != nil {
			return nil, err
		}
	}
	// 先尝试更新（按 project+chain_id），不存在再创建。
	// 避免每次保存都物理删除重建导致自增主键 id 持续增长。
	if err := b.rootChainStore.Update(ctx, def); err != nil {
		if errors.Is(err, workflow.ErrRootChainNotFound) {
			// 不存在则创建
			if err := b.rootChainStore.Create(ctx, def); err != nil {
				return nil, fmt.Errorf("%w: save root chain: %v", workflow.ErrDSLBuildFailed, err)
			}
		} else if errors.Is(err, workflow.ErrRootChainEditConflict) {
			// 并发编辑冲突原样返回，接口层据此返回 409 让前端确认是否覆盖
			return nil, err
		} else {
			return nil, fmt.Errorf("%w: update root chain: %v", workflow.ErrDSLBuildFailed, err)
		}
	}

	log.Ctx(ctx).Info().
		Str("project", def.Project).
		Str("chain_id", def.ChainID).
		Int("dsl_size", len(def.DSLJSON)).
		Msg("root chain DSL built and saved")

	return def, nil
}

// Assemble 只组装根链定义，不写库。req.BaseRelease 非空时以该发布版本的快照为底：
// 没改的节点和子链沿用快照内容，见 useReleaseNodes / useReleaseSubChains。
func (b *DSLBuilder) Assemble(ctx context.Context, req *workflow.BuildRequest) (*workflow.RootChainDef, error) {
	if req.Project == "" {
		return nil, fmt.Errorf("%w: project is required", workflow.ErrDSLBuildFailed)
	}
	if req.ChainID == "" {
		return nil, fmt.Errorf("%w: chain_id is required", workflow.ErrDSLBuildFailed)
	}
	if len(req.NodeIDs) == 0 && len(req.SubChainIDs) == 0 {
		return nil, fmt.Errorf("%w: at least one node or sub chain must be specified", workflow.ErrDSLBuildFailed)
	}
	if err := workflow.ValidateChainExecTimeoutSeconds(req.ExecTimeoutSeconds); err != nil {
		return nil, fmt.Errorf("%w: %v", workflow.ErrDSLBuildFailed, err)
	}

	// 1. 查询节点（仅当前项目）；node_ids 可能含实例后缀 baseId__N，需去重为节点定义 ID
	nodes, err := b.nodeStore.ListByIDs(ctx, req.Project, dedupBaseIDs(req.NodeIDs))
	if err != nil {
		return nil, fmt.Errorf("%w: query nodes: %v", workflow.ErrDSLBuildFailed, err)
	}

	// 2. 查询子链（仅当前项目，避免加载其他项目的子链）；循环节点的循环体子链也一并查询，用于嵌入
	subChainIDs := withLoopBodySubChainIDs(dedupBaseIDs(req.SubChainIDs), req.NodeParamOverrides, nodes)
	subChains, err := b.subChainStore.ListByIDs(ctx, req.Project, subChainIDs)
	if err != nil {
		return nil, fmt.Errorf("%w: query sub chains: %v", workflow.ErrDSLBuildFailed, err)
	}
	var baseChain *types.RuleChain
	if req.BaseRelease != nil {
		if baseChain, err = parseReleaseChain(req.BaseRelease); err != nil {
			return nil, fmt.Errorf("%w: %v", workflow.ErrDSLBuildFailed, err)
		}
		keepReleaseChainOptions(req, baseChain)
		if subChains, err = useReleaseSubChains(subChains, subChainIDs, baseChain); err != nil {
			return nil, fmt.Errorf("%w: %v", workflow.ErrDSLBuildFailed, err)
		}
	}

	log.Ctx(ctx).Debug().
		Str("project", req.Project).
		Int("node_count", len(nodes)).
		Int("sub_chain_count", len(subChains)).
		Str("chain_id", req.ChainID).
		Msg("building root chain DSL")

	// 3. 构建 RuleChain DSL
	ruleChain := b.buildRuleChain(req, nodes, subChains)
	if baseChain != nil {
		if err := useReleaseNodes(ruleChain, req, baseChain, nodes); err != nil {
			return nil, fmt.Errorf("%w: %v", workflow.ErrDSLBuildFailed, err)
		}
	}

	// 3.1 注入根节点返回值定义到 DSL（ruleChain.additionalInfo.root_responses）。
	// 必须放在序列化之前：运行时（草稿执行 / 发布版本执行）都是从 DSL 里读回该定义，
	// 因此发布快照只要带上 dsl_json 就自动携带，无需额外传参。
	injectRootResponses(ruleChain, req.RootResponses)
	// 3.2 注入根链最长执行时间（ruleChain.additionalInfo.exec_timeout_seconds），同样随 dsl_json 进入发布快照
	injectChainExecTimeout(ruleChain, req.ExecTimeoutSeconds)

	// 4. 序列化
	dslJSON := conv.String(ruleChain)

	// 5. 序列化 connections 为 JSON 存入独立字段，方便后续查看和修改
	connectionsJSON, _ := json.Marshal(req.Connections)

	// 计算当前链所有有效实例 ID（节点实例 + 子链 flow 实例），用于裁剪覆盖项
	validInstances := make(map[string]bool, len(req.NodeIDs)+len(req.SubChainIDs))
	for _, id := range req.NodeIDs {
		if id != "" {
			validInstances[id] = true
		}
	}
	for _, id := range req.SubChainIDs {
		if id != "" {
			validInstances[id] = true
		}
	}

	// 序列化前先裁剪：删除已被删除节点残留的覆盖配置，避免数据冗余/对应错误；
	// 再按节点定义同步每个实例的参数覆盖：节点已无的参数删除、节点新增的参数补充（以默认值），
	// 使 node_param_overrides 与节点实时变化保持一致。
	prunedParamOverrides := pruneOverrides(req.NodeParamOverrides, validInstances)
	nodeParamOverrides := reconcileNodeParamOverrides(prunedParamOverrides, nodes)
	// 子链实例的参数配置（子链入参来源）没有节点定义可对照，原样保留
	keepSubChainOverrides(nodeParamOverrides, prunedParamOverrides, req.SubChainIDs)
	if req.BaseRelease != nil {
		if err := keepReleaseParamOverrides(nodeParamOverrides, req, nodes); err != nil {
			return nil, fmt.Errorf("%w: %v", workflow.ErrDSLBuildFailed, err)
		}
	}

	nodeSwitchOverrides := pruneOverrides(req.NodeSwitchOverrides, validInstances)
	nodeNameOverrides := pruneOverrides(req.NodeNameOverrides, validInstances)
	nodeCollapseOverrides := pruneOverrides(req.NodeCollapseOverrides, validInstances)
	nodeMockOverrides, err := prepareNodeMockOverrides(req.NodeMockOverrides, validInstances)
	if err != nil {
		return nil, err
	}

	// 序列化 node_param_overrides 以便保存到根链，后续可恢复
	nodeParamOverridesJSON, _ := json.Marshal(nodeParamOverrides)

	// 序列化 node_switch_overrides 以便保存到根链，后续可恢复
	nodeSwitchOverridesJSON, _ := json.Marshal(nodeSwitchOverrides)

	// 序列化 node_name_overrides 以便保存到根链，后续可恢复
	nodeNameOverridesJSON, _ := json.Marshal(nodeNameOverrides)

	// 序列化 node_collapse_overrides 以便保存到根链（参数配置区收起状态），后续可恢复
	nodeCollapseOverridesJSON, _ := json.Marshal(nodeCollapseOverrides)

	// 序列化 node_mock_overrides（节点 Mock 配置）以便保存到根链草稿，后续可恢复
	nodeMockOverridesJSON, _ := json.Marshal(nodeMockOverrides)

	// 序列化 root_responses（根节点返回值定义）以便保存到根链，编排页可直接恢复
	rootResponsesJSON, _ := json.Marshal(normalizeRootResponses(req.RootResponses))

	return &workflow.RootChainDef{
		Project:               req.Project,
		ChainID:               req.ChainID,
		ChainKey:              req.ChainKey,
		Name:                  req.ChainName,
		Description:           req.Description,
		DSLJSON:               dslJSON,
		Status:                1,
		NodeIDs:               strings.Join(req.NodeIDs, ","),
		SubChainIDs:           strings.Join(req.SubChainIDs, ","),
		ConnectionsData:       string(connectionsJSON),
		NodeParamOverrides:    string(nodeParamOverridesJSON),
		NodeSwitchOverrides:   string(nodeSwitchOverridesJSON),
		NodeNameOverrides:     string(nodeNameOverridesJSON),
		NodeCollapseOverrides: string(nodeCollapseOverridesJSON),
		NodeMockOverrides:     string(nodeMockOverridesJSON),
		RootResponses:         string(rootResponsesJSON),
		BaseEditVersion:       req.BaseEditVersion,
	}, nil
}

// BuildSubChain 编排方式组装子链 DSL 并保存（新建）。
// req.ChainID 必须由调用方保证已赋值（为空时由 service 层自动生成）。
func (b *DSLBuilder) BuildSubChain(ctx context.Context, req *workflow.BuildSubChainRequest) (*workflow.SubChainDef, error) {
	def, err := b.AssembleSubChain(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := b.subChainStore.Create(ctx, def); err != nil {
		return nil, fmt.Errorf("%w: save sub chain: %v", workflow.ErrDSLBuildFailed, err)
	}

	log.Ctx(ctx).Info().
		Str("project", def.Project).
		Str("chain_id", def.ChainID).
		Int("dsl_size", len(def.DSLJSON)).
		Msg("sub chain DSL built and saved")

	return def, nil
}

// AssembleSubChain 组装子链 DSL（不保存，可用于创建或更新）。
// 子链的编排方式与 RootChain 完全一致：节点 + 连接 + 可选嵌套子链引用（flow 节点），
// 并支持 FirstNodeIndex / Configuration 等根链级配置。
func (b *DSLBuilder) AssembleSubChain(ctx context.Context, req *workflow.BuildSubChainRequest) (*workflow.SubChainDef, error) {
	if req.Project == "" {
		return nil, fmt.Errorf("%w: project is required", workflow.ErrDSLBuildFailed)
	}
	if req.ChainID == "" {
		return nil, fmt.Errorf("%w: chain_id is required", workflow.ErrDSLBuildFailed)
	}
	if len(req.NodeIDs) == 0 && len(req.SubChainIDs) == 0 {
		return nil, fmt.Errorf("%w: at least one node or sub chain must be specified", workflow.ErrDSLBuildFailed)
	}

	// 查询节点（仅当前项目）；node_ids 可能含实例后缀 baseId__N，需去重为节点定义 ID
	nodes, err := b.nodeStore.ListByIDs(ctx, req.Project, dedupBaseIDs(req.NodeIDs))
	if err != nil {
		return nil, fmt.Errorf("%w: query nodes: %v", workflow.ErrDSLBuildFailed, err)
	}

	// 查询嵌套子链（仅当前项目）；循环节点的循环体子链也一并查询，用于嵌入
	subChains, err := b.subChainStore.ListByIDs(ctx, req.Project, withLoopBodySubChainIDs(dedupBaseIDs(req.SubChainIDs), req.NodeParamOverrides, nodes))
	if err != nil {
		return nil, fmt.Errorf("%w: query sub chains: %v", workflow.ErrDSLBuildFailed, err)
	}

	// 复用根链节点构建逻辑（含 flow 节点生成 + 连接转换 + FirstNodeIndex/Configuration）
	fullReq := &workflow.BuildRequest{
		Project:             req.Project,
		ChainID:             req.ChainID,
		ChainName:           req.ChainName,
		Description:         req.Description,
		NodeIDs:             req.NodeIDs,
		SubChainIDs:         req.SubChainIDs,
		Connections:         req.Connections,
		DebugMode:           req.DebugMode,
		Configuration:       req.Configuration,
		FirstNodeIndex:      req.FirstNodeIndex,
		NodeParamOverrides:  req.NodeParamOverrides,
		NodeSwitchOverrides: req.NodeSwitchOverrides,
		NodeNameOverrides:   req.NodeNameOverrides,
	}
	ruleChain := b.buildRuleChain(fullReq, nodes, subChains)
	if err := checkSubChainNodes(ruleChain.Metadata.Nodes); err != nil {
		return nil, err
	}
	// 子链标记为非 Root
	ruleChain.RuleChain.Root = false
	// 子链返回值定义与根链一样写入 DSL（additionalInfo.root_responses），随子链内容嵌入引用它的链
	injectRootResponses(ruleChain, req.RootResponses)

	dslJSON, err := json.Marshal(ruleChain)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal dsl: %v", workflow.ErrDSLBuildFailed, err)
	}

	// 计算当前链所有有效实例 ID（节点实例 + 子链 flow 实例），用于裁剪覆盖项
	validInstances := make(map[string]bool, len(req.NodeIDs)+len(req.SubChainIDs))
	for _, id := range req.NodeIDs {
		if id != "" {
			validInstances[id] = true
		}
	}
	for _, id := range req.SubChainIDs {
		if id != "" {
			validInstances[id] = true
		}
	}

	// 序列化前先裁剪：删除已被删除节点残留的覆盖配置，避免数据冗余/对应错误
	nodeParamOverrides := pruneOverrides(req.NodeParamOverrides, validInstances)
	nodeSwitchOverrides := pruneOverrides(req.NodeSwitchOverrides, validInstances)
	nodeNameOverrides := pruneOverrides(req.NodeNameOverrides, validInstances)
	nodeCollapseOverrides := pruneOverrides(req.NodeCollapseOverrides, validInstances)

	// 序列化溯源字段
	connectionsJSON, _ := json.Marshal(req.Connections)
	nodeParamOverridesJSON, _ := json.Marshal(nodeParamOverrides)
	nodeSwitchOverridesJSON, _ := json.Marshal(nodeSwitchOverrides)
	nodeNameOverridesJSON, _ := json.Marshal(nodeNameOverrides)
	nodeCollapseOverridesJSON, _ := json.Marshal(nodeCollapseOverrides)

	return &workflow.SubChainDef{
		Project:               req.Project,
		ChainID:               req.ChainID,
		Name:                  req.ChainName,
		Description:           req.Description,
		DSLJSON:               string(dslJSON),
		Status:                1,
		SubChainIDs:           strings.Join(req.SubChainIDs, ","),
		NodeIDs:               strings.Join(req.NodeIDs, ","),
		ConnectionsData:       string(connectionsJSON),
		NodeParamOverrides:    string(nodeParamOverridesJSON),
		NodeSwitchOverrides:   string(nodeSwitchOverridesJSON),
		NodeNameOverrides:     string(nodeNameOverridesJSON),
		NodeCollapseOverrides: string(nodeCollapseOverridesJSON),
	}, nil
}

// rootResponsesDSLKey 根节点返回值定义在 DSL 中的存放键。
// 放在 ruleChain.additionalInfo 下（rulego 的扩展字段，不影响引擎执行），
// 使草稿与发布快照都只要带 dsl_json 就能读到该定义。
const rootResponsesDSLKey = "root_responses"

// normalizeRootResponses 清洗根节点返回值定义：去掉空 key，并规范化字段空白。
// 返回 nil 表示没有有效定义（此时调用方不要写入空数组，避免污染 DSL 与数据库）。
func normalizeRootResponses(items []workflow.RootResponseItem) []workflow.RootResponseItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]workflow.RootResponseItem, 0, len(items))
	for _, it := range items {
		key := strings.TrimSpace(it.Key)
		if key == "" {
			continue
		}
		out = append(out, workflow.RootResponseItem{
			Key:   key,
			Label: strings.TrimSpace(it.Label),
			Type:  strings.TrimSpace(it.Type),
			Value: strings.TrimSpace(it.Value),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// injectRootResponses 将根节点返回值定义写入 DSL 的 ruleChain.additionalInfo.root_responses。
// 无有效定义时不写入（并清掉可能残留的旧值），保证 DSL 干净。
func injectRootResponses(ruleChain *types.RuleChain, items []workflow.RootResponseItem) {
	if ruleChain == nil {
		return
	}
	normalized := normalizeRootResponses(items)
	if len(normalized) == 0 {
		if ruleChain.RuleChain.AdditionalInfo != nil {
			delete(ruleChain.RuleChain.AdditionalInfo, rootResponsesDSLKey)
		}
		return
	}
	if ruleChain.RuleChain.AdditionalInfo == nil {
		ruleChain.RuleChain.AdditionalInfo = make(map[string]interface{})
	}
	ruleChain.RuleChain.AdditionalInfo[rootResponsesDSLKey] = normalized
}

// injectChainExecTimeout 将根链最长执行时间写入 DSL 的 ruleChain.additionalInfo.exec_timeout_seconds。
// seconds <= 0 表示未配置：不写入并清掉可能残留的旧值，执行时按默认值。
func injectChainExecTimeout(ruleChain *types.RuleChain, seconds int) {
	if ruleChain == nil {
		return
	}
	if seconds <= 0 {
		if ruleChain.RuleChain.AdditionalInfo != nil {
			delete(ruleChain.RuleChain.AdditionalInfo, workflow.ChainExecTimeoutDSLKey)
		}
		return
	}
	if ruleChain.RuleChain.AdditionalInfo == nil {
		ruleChain.RuleChain.AdditionalInfo = make(map[string]interface{})
	}
	ruleChain.RuleChain.AdditionalInfo[workflow.ChainExecTimeoutDSLKey] = seconds
}

// instanceRef 描述一个编排中的节点实例：baseId 为节点定义 ID，instanceId 为 DSL 中
// 实际使用的唯一节点 ID（同一节点可多次添加，instanceId 形如 baseId__<随机段>，全局唯一）。
type instanceRef struct {
	baseId     string
	instanceId string
}

// dedupBaseIDs 将可能含实例后缀（baseId__N）的 ID 列表去重为节点定义 ID，用于查询节点定义。
func dedupBaseIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		base := raw
		if i := strings.Index(raw, "__"); i >= 0 {
			base = raw[:i]
		}
		if base == "" || seen[base] {
			continue
		}
		seen[base] = true
		out = append(out, base)
	}
	return out
}

// parseInstanceRefs 将编排传入的 ID 列表（可能含 baseId__N 后缀）解析为实例引用列表。
func parseInstanceRefs(ids []string) []instanceRef {
	out := make([]instanceRef, 0, len(ids))
	for _, raw := range ids {
		if raw == "" {
			continue
		}
		base := raw
		if i := strings.Index(raw, "__"); i >= 0 {
			base = raw[:i]
		}
		out = append(out, instanceRef{baseId: base, instanceId: raw})
	}
	return out
}

// pruneOverrides 仅保留 key 存在于 valid 集合中的覆盖项，删除已不存在节点（如被删除的节点）
// 对应的覆盖配置，避免 node_param_overrides / node_switch_overrides / node_name_overrides 残留
// 过期数据造成冗余或对应错误。
// prepareNodeMockOverrides 裁剪掉已删除节点的 Mock 配置，并校验开启的 Mock；
// 未开启的允许是填写中的半成品，原样保存。
func prepareNodeMockOverrides(m map[string]*nodemock.Config, valid map[string]bool) (map[string]*nodemock.Config, error) {
	out := pruneOverrides(m, valid)
	for instanceID, cfg := range out {
		if cfg == nil {
			delete(out, instanceID)
			continue
		}
		if cfg.Enabled {
			if err := cfg.Validate(); err != nil {
				return nil, fmt.Errorf("%w: 节点 %s 的 Mock 配置有误: %v", workflow.ErrDSLBuildFailed, instanceID, err)
			}
		}
	}
	return out, nil
}

func pruneOverrides[V any](m map[string]V, valid map[string]bool) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		if valid[k] {
			out[k] = v
		}
	}
	return out
}

// reconcileNodeParamOverrides 对 node_param_overrides 中每个节点的参数做与节点定义的同步：
//   - 若该节点已不存在（被删除）：pruneOverrides 已先行按 validInstances 裁掉，故此处不会进入；
//   - 覆盖节点为「无节点定义的内置节点」（如 custom/ReturnValue 返回值节点）：无定义即无参数默认值可同步，
//     整条覆盖原样保留（其参数 key 来自根链返回值定义，不依赖节点定义）；
//   - 覆盖中某参数在节点定义中存在 → 保留该对象；
//   - 覆盖中某参数在节点定义中不存在 → 删除（节点已移除该参数）；
//   - 节点定义中存在但覆盖中缺少的参数 → 以节点默认值补充上来。
//
// overrides 以实例 ID（形如 baseId__N）为 key，节点参数 key 为内层 key。
func reconcileNodeParamOverrides(overrides map[string]map[string]interface{}, nodes []*workflow.NodeDef) map[string]map[string]interface{} {
	// baseId -> 参数默认值（key -> 节点 DB 默认值），用于补充缺失参数
	paramDefaults := make(map[string]map[string]*confPackage.NodeConfigOverrideArgument, len(nodes))
	condSwitchNodes := make(map[string]bool) // 条件判断节点：编排时可在本链定义参数，这些参数不在节点定义里，需保留
	for _, nd := range nodes {
		if nd.Type == common.CondSwitchNodeTypeName {
			condSwitchNodes[nd.NodeID] = true
		}
		defs := make(map[string]*confPackage.NodeConfigOverrideArgument)
		if len(nd.Params) > 0 {
			var args []*confPackage.NodeConfigArgument
			if err := json.Unmarshal(nd.Params, &args); err == nil {
				for _, a := range args {
					if a.Key == "" {
						continue
					}
					defs[a.Key] = &confPackage.NodeConfigOverrideArgument{
						Private: false,
						Src:     "fixed",
						Value:   a.Value,
					}
				}
			}
		}
		paramDefaults[nd.NodeID] = defs
	}

	out := make(map[string]map[string]interface{}, len(overrides))
	for instId, entry := range overrides {
		baseId := instId
		if idx := strings.Index(instId, "__"); idx >= 0 {
			baseId = instId[:idx]
		}
		defaults, ok := paramDefaults[baseId]
		if !ok {
			// 节点已不存在：丢弃该覆盖项（避免引用过期节点参数）
			continue
		}
		// 条件判断节点：编排里定义过参数时以编排为准，只保留本链参数定义及其来源配置，
		// 不再按节点定义补回参数（节点定义参数在拉入时已带入，用户在编排里删掉的不应再出现）
		if raw, ok := entry[common.ParamInputDefsKey]; ok && condSwitchNodes[baseId] {
			newEntry := map[string]interface{}{common.ParamInputDefsKey: raw}
			if m, ok := raw.(map[string]any); ok {
				raw = m["value"]
			}
			for _, d := range parseParamInputDefs(raw) {
				if v, has := entry[d.Key]; has {
					newEntry[d.Key] = v
				}
			}
			out[instId] = newEntry
			continue
		}
		// 若节点定义中解析不出任何参数 key（如 Params 为空或非标准格式），
		// 无法判断哪些参数有效，则保持该实例原有覆盖不变，避免误删/污染。
		if len(defaults) == 0 {
			out[instId] = entry
			continue
		}
		newEntry := make(map[string]interface{})
		// 保留节点定义中存在、且覆盖中也有的参数
		for k, v := range entry {
			if _, exists := defaults[k]; exists {
				newEntry[k] = v
			}
		}
		// 补充节点定义中有但覆盖中缺失的参数（以节点默认值为准）
		for k, dv := range defaults {
			if _, has := entry[k]; !has {
				newEntry[k] = dv
			}
		}
		out[instId] = newEntry
	}
	return out
}

// sortBindConfigsByKey 按 Key 稳定排序 []*param.BindConfig，使 DSL 中的 arguments / responses
// 顺序与节点定义保持一致、可读且稳定（更新时不受遍历顺序影响）。
func sortBindConfigsByKey(bcs []*param.BindConfig) {
	sort.Slice(bcs, func(i, j int) bool {
		return bcs[i].Key < bcs[j].Key
	})
}
func sortRespConfigsByKey(bcs []*confPackage.NodeConfigResponse) {
	sort.Slice(bcs, func(i, j int) bool {
		return bcs[i].Key < bcs[j].Key
	})
}

// buildRuleNodes 将节点实例引用转换为 rulego RuleNode 列表（含参数覆盖策略合并）。
// 同一节点定义可出现多次，每次使用各自的 instanceId 作为 RuleNode ID，
// 参数覆盖 override key 也以 instanceId 匹配，从而实现同一节点在编排中添加多次。
func (b *DSLBuilder) buildRuleNodes(instances []instanceRef, defById map[string]*workflow.NodeDef, overrides map[string]map[string]interface{}, switchOverrides map[string]string, nameOverrides map[string]string) []*types.RuleNode {
	ruleNodes := make([]*types.RuleNode, 0, len(instances))
	for _, inst := range instances {
		node, ok := defById[inst.baseId]
		if !ok {
			continue
		}
		config := make(types.Configuration)
		if len(node.Configuration) > 0 {
			_ = json.Unmarshal(node.Configuration, &config)
		}

		// 解析节点参数定义（带策略），使用 param 包的覆盖策略合并用户输入与节点默认值
		// Params 格式: [{"key":"url","value":"https://default.com","policy":"backend+"}, ...]
		var bindConfigs []*param.BindConfig
		if len(node.Params) > 0 {
			// 注意：必须用标准 json.Unmarshal，不要用 conv.Unmarshal。
			// conv.Unmarshal 内部先走 copier 反射（依赖 go-plat-utils 版本/字段名），
			// 对 []*param.BindConfig 不可靠，可能静默产出空切片；与 reconcileNodeParamOverrides 保持一致。
			if err := json.Unmarshal(node.Params, &bindConfigs); err != nil {
				log.Ctx(context.Background()).Warn().Str("node_id", inst.baseId).Err(err).Msg("parse node.Params failed")
			}
		}

		// 构建用户传入参数（frontend），override key 使用实例 ID 以区分同一节点的多次添加
		frontendMap := make(map[string]any)
		frontendSrc := make(map[string]string)  // 记录每个覆盖参数的来源 src，用于设置 DSL 的 policy
		frontendType := make(map[string]string) // 记录每个覆盖参数的类型 type，用于写入 DSL arguments 的 BindConfig.Type
		privateKeys := make([]string, 0)        // 私有参数 key 列表（需从入参二级结构取值）
		if nodeOverrides, ok := overrides[inst.instanceId]; ok {
			for k, v := range nodeOverrides {
				// 兼容两种格式：
				//  - 新格式：{ "src": "fixed/upstream/entry", "value": "<最终值>", "type": "<类型>" }（对象）
				//  - 旧格式：直接是字符串值（纯值）
				// 取其中的 value 作为写入节点 arguments 的最终值。
				if m, ok := v.(map[string]any); ok {
					if val, exists := m["value"]; exists {
						if k != "" {
							frontendMap[k] = val
						}
						if src, ok := m["src"].(string); ok {
							frontendSrc[k] = src
						}
						// 记录覆盖参数的类型（如返回值节点，无节点定义，type 由前端按根返回值定义带入）
						if t, ok := m["type"].(string); ok && t != "" {
							frontendType[k] = t
						}
						// 记录私有参数 key，供 DSL 持久化
						if pv, ok := m["private"].(bool); ok && pv {
							privateKeys = append(privateKeys, k)
						}
						continue
					}
				}
				if k != "" {
					frontendMap[k] = v
				}
			}
		}

		// 调用根链节点：选中的目标根链 ID 以保留 key 存在参数覆盖里，移到 configuration.target_chain_id，
		// 不作为入参传给目标根链。
		if node.Type == common.RootChainCallNodeTypeName {
			// 节点定义固定了目标根链：返回值以节点定义为准，没定义返回值时写空数组，运行时输出 {}
			if strings.TrimSpace(conv.String(config[common.RootChainCallConfigKey])) != "" {
				if _, ok := config[activity.Responses]; !ok {
					config[activity.Responses] = []any{}
				}
			}
			if v, ok := frontendMap[common.RootChainCallTargetKey].(string); ok && strings.TrimSpace(v) != "" {
				config[common.RootChainCallConfigKey] = strings.TrimSpace(v)
			}
			delete(frontendMap, common.RootChainCallTargetKey)
			delete(frontendSrc, common.RootChainCallTargetKey)
			delete(frontendType, common.RootChainCallTargetKey)
			keptKeys := privateKeys[:0]
			for _, k := range privateKeys {
				if k != common.RootChainCallTargetKey {
					keptKeys = append(keptKeys, k)
				}
			}
			privateKeys = keptKeys
		}

		// 参数输入节点 / 条件判断节点：编排时在本链定义的参数（参数名/类型/说明/默认值）以保留 key 存在参数覆盖里，
		// 移到 configuration.input_params，不作为参数解析；参数说明同时写入 additionalInfo.node_param_labels 供执行页展示。
		// 条件判断节点拉入编排时已带入节点定义参数，编排里定义过参数后以编排为准，各参数的来源仍按普通参数写入 arguments。
		var inputParamLabels map[string]string
		if node.Type == common.ParamInputNodeTypeName || node.Type == common.CondSwitchNodeTypeName {
			if raw, ok := frontendMap[common.ParamInputDefsKey]; ok {
				defs := parseParamInputDefs(raw)
				config[common.ParamInputConfigKey] = defs
				// 条件判断节点：编排里定义过参数时以编排为准，节点定义里有、编排里删掉的参数不再写入 arguments
				if node.Type == common.CondSwitchNodeTypeName {
					defKeys := make(map[string]bool, len(defs))
					for _, d := range defs {
						defKeys[d.Key] = true
					}
					keptBinds := make([]*param.BindConfig, 0, len(bindConfigs))
					for _, bc := range bindConfigs {
						if bc != nil && defKeys[bc.Key] {
							keptBinds = append(keptBinds, bc)
						}
					}
					bindConfigs = keptBinds
					for k := range frontendMap {
						if k != common.ParamInputDefsKey && !defKeys[k] {
							delete(frontendMap, k)
						}
					}
				}
				inputParamLabels = make(map[string]string, len(defs))
				for _, d := range defs {
					inputParamLabels[d.Key] = d.Label
				}
			}
			delete(frontendMap, common.ParamInputDefsKey)
			delete(frontendSrc, common.ParamInputDefsKey)
			delete(frontendType, common.ParamInputDefsKey)
			keptKeys := privateKeys[:0]
			for _, k := range privateKeys {
				if k != common.ParamInputDefsKey {
					keptKeys = append(keptKeys, k)
				}
			}
			privateKeys = keptKeys
		}

		// 循环节点：循环配置（模式、数据来源、循环体等，JSON 对象）以保留 key 存在参数覆盖里，移到 configuration.loop，
		// 不作为入参；其余覆盖参数是循环体为根链时传给目标根链的入参映射。
		if node.Type == common.LoopNodeTypeName {
			// 节点定义里已配置循环（items_type + 循环体子链）时以节点定义为准，忽略实例上残留的循环配置
			if raw, ok := frontendMap[common.LoopConfigKey]; ok && !isDefLoopConfig(config[common.LoopConfigField]) {
				if loopCfg := parseLoopConfigOverride(raw); loopCfg != nil {
					config[common.LoopConfigField] = loopCfg
				}
			}
			delete(frontendMap, common.LoopConfigKey)
			delete(frontendSrc, common.LoopConfigKey)
			delete(frontendType, common.LoopConfigKey)
			keptKeys := privateKeys[:0]
			for _, k := range privateKeys {
				if k != common.LoopConfigKey {
					keptKeys = append(keptKeys, k)
				}
			}
			privateKeys = keptKeys
		}

		// 编排参数来源对应的 DSL policy（不改节点参数定义本身，仅在此处改写 DSL）：
		//  - ref_node（调用传入）：调用方本身就是来源，保留节点定义默认 policy（调用方优先）
		//  - ref_act（引用前序）：已配置来源 → 强制后台 PolicyBackendOnly，调用方同名不可覆盖
		//  - value（固定配置）且值为空：回退到节点参数定义里的默认 policy
		//  - value（固定配置）且值非空：已配置来源 → 强制后台 PolicyBackendOnly
		isEmptyValue := func(v any) bool {
			if v == nil {
				return true
			}
			s, ok := v.(string)
			return ok && s == ""
		}
		resolvePolicy := func(src string, v any, defaultPolicy param.KeySourcePolicy) param.KeySourcePolicy {
			switch src {
			case "ref_node":
				return defaultPolicy // 调用传入：保持调用方优先
			case "ref_act":
				return param.KeyPolicyBackendOnly // 引用前序：强制后台
			default: // value / 无来源
				if isEmptyValue(v) {
					return defaultPolicy // 固定配置为空：回退到节点参数定义默认 policy
				}
				return param.KeyPolicyBackendOnly // 固定配置非空：强制后台
			}
		}

		if len(bindConfigs) > 0 {
			// 将用户覆盖值合并进 BindConfig 数组（保留 key/value/policy），
			// 不直接展开为具体值，便于后期执行时按 policy 判断是否需要直接覆盖。
			args := make([]*param.BindConfig, 0)
			usedKeys := make(map[string]bool, len(bindConfigs))
			for _, bc := range bindConfigs {
				if v, ok := frontendMap[bc.Key]; ok {
					nb := *bc // 复制，避免修改节点定义缓存
					nb.Value = v
					// 编排里已配置来源：按来源改写 DSL 的 policy，避免调用方传同名参数覆盖配置的来源
					nb.Policy = resolvePolicy(frontendSrc[bc.Key], v, bc.Policy)
					// 前端带入的类型优先（如返回值节点无节点定义，type 由前端提供）；否则保留节点定义默认 type
					if t, ok := frontendType[bc.Key]; ok && t != "" {
						nb.Type = t
					}
					if nb.Key == "" {
						continue
					}
					args = append(args, &nb)
					usedKeys[bc.Key] = true
				} else {
					if bc.Key == "" {
						continue
					}
					args = append(args, bc)
				}
			}
			// 循环节点：参数定义里只有 loop_items，循环体为根链时传给目标根链的入参映射不在定义里，同样保留；
			// 条件判断节点：本链定义的参数不在节点定义里，同样写入 arguments
			if node.Type == common.LoopNodeTypeName || node.Type == common.CondSwitchNodeTypeName {
				for k, v := range frontendMap {
					if k == "" || usedKeys[k] {
						continue
					}
					args = append(args, &param.BindConfig{Key: k, Value: v, Type: frontendType[k], Policy: resolvePolicy(frontendSrc[k], v, param.KeyPolicyFrontendPriority)})
				}
			}
			// 按 key 自动排序，保证 DSL 稳定可读、与节点参数定义实时一致
			sortBindConfigsByKey(args)
			config[activity.Arguments] = args
		} else if len(frontendMap) > 0 {
			// 无参数定义时的兜底：仍以 BindConfig 数组格式保存，便于后期判断覆盖策略
			args := make([]*param.BindConfig, 0)
			for k, v := range frontendMap {
				if k == "" {
					continue
				}
				args = append(args, &param.BindConfig{Key: k, Value: v, Type: frontendType[k], Policy: resolvePolicy(frontendSrc[k], v, param.KeyPolicyFrontendPriority)})
			}
			sortBindConfigsByKey(args)
			config[activity.Arguments] = args
		}

		// responses：取节点定义中的返回值配置（config 已实时从 node.Configuration 加载），
		// 按 key 自动排序，确保与节点实时变化保持一致、顺序稳定。
		if raw, ok := config[activity.Responses]; ok && raw != nil {
			var respArr []*confPackage.NodeConfigResponse
			if b, _ := json.Marshal(raw); len(b) > 0 && string(b) != "null" {
				if err := json.Unmarshal(b, &respArr); err == nil && len(respArr) > 0 {
					sortRespConfigsByKey(respArr)
					config[activity.Responses] = respArr
				}
			}
		}

		addInfo := make(map[string]interface{})
		if len(node.AdditionalInfo) > 0 {
			_ = json.Unmarshal(node.AdditionalInfo, &addInfo)
		}

		// 将节点参数定义（含 label）注入 additionalInfo，供执行页展示「参数key（中文名）」。
		// 节点参数定义格式：[{"key":"url","label":"请求URL","type":"string",...}]
		if len(node.Params) > 0 {
			var paramDefs []struct {
				Key   string `json:"key"`
				Label string `json:"label"`
			}
			if _ = json.Unmarshal(node.Params, &paramDefs); len(paramDefs) > 0 {
				labelMap := make(map[string]string, len(paramDefs))
				for _, p := range paramDefs {
					if p.Key != "" {
						labelMap[p.Key] = p.Label
					}
				}
				labelJSON, _ := json.Marshal(labelMap)
				addInfo["node_param_labels"] = string(labelJSON)
			}
		}

		if len(inputParamLabels) > 0 {
			labelJSON, _ := json.Marshal(inputParamLabels)
			addInfo["node_param_labels"] = string(labelJSON)
		}

		// 将私有参数 key 注入 additionalInfo，随 DSL 持久化，便于编排回显时恢复「是否私有」状态
		if len(privateKeys) > 0 {
			privJSON, _ := json.Marshal(privateKeys)
			addInfo["node_private_params"] = string(privJSON)
		}

		// 应用每节点 switch_condition 覆盖（仅本链生效）：写入该 DSL 节点 configuration.node_config.switch_condition，不改节点定义。
		// 覆盖键为节点实例 instanceId（形如 baseId__random），仅 Activity / CondSwitch / RootChainCall 节点有意义。
		if sw, ok := switchOverrides[inst.instanceId]; ok && strings.TrimSpace(sw) != "" {
			if node.Type == common.ActivityNodeTypeName || node.Type == common.CondSwitchNodeTypeName || node.Type == common.RootChainCallNodeTypeName {
				nc, _ := config["node_config"].(map[string]any)
				if nc == nil {
					nc = make(map[string]any)
				}
				nc["switch_condition"] = strings.TrimSpace(sw)
				config["node_config"] = nc
			}
		}

		// 应用每节点实例名称覆盖（仅本链生效）：写入该 DSL 节点 Name，不改节点定义。
		// 覆盖键为节点实例 instanceId（形如 baseId__random）。
		nodeName := node.Name
		if nm, ok := nameOverrides[inst.instanceId]; ok && strings.TrimSpace(nm) != "" {
			nodeName = strings.TrimSpace(nm)
		}

		ruleNodes = append(ruleNodes, &types.RuleNode{
			Id:             inst.instanceId,
			Type:           node.Type,
			Name:           nodeName,
			DebugMode:      node.DebugMode,
			Configuration:  config,
			AdditionalInfo: addInfo,
		})
	}
	return ruleNodes
}

// buildRuleChain 组装完整的 types.RuleChain 结构体。
func (b *DSLBuilder) buildRuleChain(req *workflow.BuildRequest, nodeDefs []*workflow.NodeDef, subChains []*workflow.SubChainDef) *types.RuleChain {
	// 构建 metadata nodes
	var ruleNodes []*types.RuleNode
	idMap := make(map[string]bool) // 用于检测 ID 冲突

	// 3a. 添加主链节点（支持同一节点多次添加，实例 ID 形如 baseId__N）
	defById := make(map[string]*workflow.NodeDef, len(nodeDefs))
	for _, nd := range nodeDefs {
		defById[nd.NodeID] = nd
	}
	instances := parseInstanceRefs(req.NodeIDs)
	mainNodes := b.buildRuleNodes(instances, defById, req.NodeParamOverrides, req.NodeSwitchOverrides, req.NodeNameOverrides)
	for _, n := range mainNodes {
		idMap[n.Id] = true
	}
	ruleNodes = append(ruleNodes, mainNodes...)

	// 3b. 处理子链：为每个子链实例创建一个调用子链节点（custom/SubChainCall），
	// configuration.ruleChainId 为 project:子链ID，targetId 为引擎池里的子链 ID。
	// 旧数据里的 type="flow" 节点仍由 rulego 原生 flow 组件执行。
	// 子链 DSL 需提前加载到 rulego pool 中。
	// 同一子链可添加多次：sub_chain_ids 里是实例 ID（形如 F000001__ab12c），每个实例生成一个 flow 节点，
	// 节点 ID 即实例 ID（连线、参数覆盖都按实例 ID 对应），引用的子链仍是 project:子链ID。
	// 不带后缀的旧数据（F000001）实例 ID 与子链 ID 相同，照常可用。
	subByID := make(map[string]*workflow.SubChainDef, len(subChains))
	for _, sc := range subChains {
		subByID[sc.ChainID] = sc
	}
	// 与节点一样，子链内容在保存时嵌入本链 DSL（additionalInfo.embedded_sub_chains），flow 节点 targetId 指向嵌入的子链，
	// 执行时用保存时的子链内容；子链修改后需重新编辑保存本链才会用上最新内容。子链 DSL 无效时退回按子链 ID 实时加载。
	embedHolder := &types.RuleChain{}
	embeddedIDs := make(map[string]string, len(subChains))
	for _, sc := range subChains {
		if eid, err := engine.EmbedSubChain(embedHolder, sc.ChainID, sc.DSLJSON); err == nil {
			embeddedIDs[sc.ChainID] = eid
		} else {
			log.Ctx(context.Background()).Warn().Str("sub_chain_id", sc.ChainID).Err(err).Msg("embed sub chain failed, fallback to live sub chain")
		}
	}
	// 循环节点的循环体子链同样嵌入，loop.body_target 指向嵌入的子链 ID；未能嵌入时清掉，执行时按子链 ID 实时加载
	for _, n := range mainNodes {
		if n.Type != common.LoopNodeTypeName {
			continue
		}
		loop, ok := n.Configuration[common.LoopConfigField].(map[string]any)
		if !ok || !isLoopSubChainBody(loop) {
			continue
		}
		if eid, ok := embeddedIDs[strings.TrimSpace(conv.String(loop["body_id"]))]; ok {
			loop["body_target"] = eid
		} else {
			delete(loop, "body_target")
		}
	}
	for _, inst := range parseInstanceRefs(req.SubChainIDs) {
		sc, ok := subByID[inst.baseId]
		if !ok {
			continue
		}
		flowNodeID := inst.instanceId
		// 冲突检测（极端情况下子链实例 ID 与节点实例 ID 冲突，或同一实例 ID 重复传入）
		if idMap[flowNodeID] {
			flowNodeID = inst.instanceId + "_dup"
		}
		idMap[flowNodeID] = true

		// 子链引用必须与 engine 加载子链时用的 pool key 一致：project:chainID。
		// 执行只认 targetId；ruleChainId 保留给发布检查、前端解析使用。
		poolKey := req.Project + ":" + sc.ChainID
		targetKey := poolKey
		if eid, ok := embeddedIDs[sc.ChainID]; ok {
			targetKey = req.Project + ":" + eid
		}
		// 子链实例按普通节点处理（custom/SubChainCall）：入参按本实例的参数配置解析后作为子链内的 arguments，
		// 子链返回值写入本节点 steps.<实例ID>.responses，供下游引用。
		flowNode := &types.RuleNode{
			Id:   flowNodeID,
			Type: common.SubChainCallNodeTypeName,
			Name: sc.Name,
			Configuration: types.Configuration{
				"ruleChainId":      poolKey,
				"targetId":         targetKey,
				activity.Arguments: subChainCallArguments(req.NodeParamOverrides[inst.instanceId]),
			},
		}
		if nm, ok := req.NodeNameOverrides[inst.instanceId]; ok && strings.TrimSpace(nm) != "" {
			flowNode.Name = strings.TrimSpace(nm)
		}
		// 本实例的路由条件（与 Activity/CondSwitch 节点同一位置）：按子链入参与返回值求值后分流
		if sw, ok := req.NodeSwitchOverrides[inst.instanceId]; ok && strings.TrimSpace(sw) != "" {
			flowNode.Configuration["node_config"] = map[string]any{"switch_condition": strings.TrimSpace(sw)}
		}
		ruleNodes = append(ruleNodes, flowNode)
	}

	// 4. 构建连接关系
	connections := make([]types.NodeConnection, 0, len(req.Connections))
	for _, conn := range req.Connections {
		// 子链 Flow Node 的 ID 即子链实例 ID，无需再加 flow_ 前缀转换。
		fromID := conn.FromID
		toID := conn.ToID
		connections = append(connections, types.NodeConnection{
			FromId: fromID,
			ToId:   toID,
			Type:   conn.Type,
			Label:  conn.Label,
		})
	}

	// 5. 组装 RuleChain
	debugMode := req.DebugMode
	firstNodeIndex := req.FirstNodeIndex
	config := make(types.Configuration)
	if len(req.Configuration) > 0 {
		_ = json.Unmarshal(req.Configuration, &config)
	}

	return &types.RuleChain{
		RuleChain: types.RuleChainBaseInfo{
			ID:             req.ChainID,
			Name:           req.ChainName,
			DebugMode:      debugMode,
			Root:           true,
			Disabled:       false,
			Configuration:  config,
			AdditionalInfo: embedHolder.RuleChain.AdditionalInfo,
		},
		Metadata: types.RuleMetadata{
			FirstNodeIndex: firstNodeIndex,
			Nodes:          ruleNodes,
			Connections:    connections,
		},
	}
}

// parseParamInputDefs 解析参数输入节点的参数定义：前端以 JSON 字符串保存，也兼容直接是数组；
// 去掉空参数名和重复参数名，解析失败返回空列表。
func parseParamInputDefs(raw any) []*workflow.ParamInputDef {
	var b []byte
	if str, ok := raw.(string); ok {
		b = []byte(str)
	} else {
		b, _ = json.Marshal(raw)
	}
	var defs []*workflow.ParamInputDef
	if err := json.Unmarshal(b, &defs); err != nil {
		log.Ctx(context.Background()).Warn().Err(err).Msg("parse param input defs failed")
		return []*workflow.ParamInputDef{}
	}
	out := make([]*workflow.ParamInputDef, 0, len(defs))
	seen := make(map[string]bool, len(defs))
	for _, d := range defs {
		if d == nil {
			continue
		}
		d.Key = strings.TrimSpace(d.Key)
		if d.Label == "" {
			d.Label = d.Description // 兼容旧数据：只有说明时作为名称
		}
		d.Description = ""
		if d.Key == "" || seen[d.Key] {
			continue
		}
		seen[d.Key] = true
		out = append(out, d)
	}
	return out
}

// parseLoopConfigOverride 解析编排时保存的循环配置：可以是 JSON 字符串或对象（返回副本），解析失败返回 nil。
func parseLoopConfigOverride(raw any) map[string]any {
	var b []byte
	switch v := raw.(type) {
	case string:
		b = []byte(strings.TrimSpace(v))
	default:
		// 对象也走一次序列化，复制出新 map，后续写入 body_target 不会改到请求里的参数覆盖
		b, _ = json.Marshal(v)
	}
	if len(b) == 0 {
		return nil
	}
	out := make(map[string]any)
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// subChainCallArguments 把子链实例的参数配置（node_param_overrides[实例ID]，与普通节点同结构）转成
// 调用子链节点的 arguments：每个入参的取值表达式（固定值 / {{steps.x...}} / {{arguments.x}}）。
// 没有配置任何入参时返回空数组。
func subChainCallArguments(overrides map[string]interface{}) []*param.BindConfig {
	args := make([]*param.BindConfig, 0, len(overrides))
	for k, v := range overrides {
		if k == "" {
			continue
		}
		bc := &param.BindConfig{Key: k, Policy: param.KeyPolicyBackendOnly}
		if m, ok := v.(map[string]any); ok {
			bc.Value = m["value"]
			if t, ok := m["type"].(string); ok {
				bc.Type = t
			}
		} else {
			bc.Value = v
		}
		args = append(args, bc)
	}
	sortBindConfigsByKey(args)
	return args
}

// keepSubChainOverrides 把子链实例的参数配置从裁剪后的覆盖项补回 out：reconcileNodeParamOverrides 只按节点定义
// 保留覆盖项，子链实例没有节点定义会被丢弃，这里按 sub_chain_ids 里的实例 ID 原样保留。
func keepSubChainOverrides(out, pruned map[string]map[string]interface{}, subChainIDs []string) {
	if out == nil {
		return
	}
	for _, id := range subChainIDs {
		if entry, ok := pruned[id]; ok {
			out[id] = entry
		}
	}
}

// withLoopBodySubChainIDs 在子链 ID 列表后追加循环节点（循环体为子链）引用的子链 ID，去重。
// 循环体来自两处：节点定义里配置的循环（configuration.loop）；按实例配置的循环，
// 以保留 key 存在 node_param_overrides 里（{src, value} 或直接是配置）。
func withLoopBodySubChainIDs(ids []string, overrides map[string]map[string]interface{}, nodes []*workflow.NodeDef) []string {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		seen[id] = true
	}
	for _, n := range nodes {
		if n == nil || n.Type != common.LoopNodeTypeName {
			continue
		}
		if cfg := nodeDefLoopConfig(n); cfg != nil {
			if id := strings.TrimSpace(conv.String(cfg["body_id"])); id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	instIDs := make([]string, 0, len(overrides))
	for instID := range overrides {
		instIDs = append(instIDs, instID)
	}
	sort.Strings(instIDs)
	for _, instID := range instIDs {
		raw, ok := overrides[instID][common.LoopConfigKey]
		if !ok {
			continue
		}
		if m, ok := raw.(map[string]any); ok {
			if v, ok := m["value"]; ok {
				raw = v
			}
		}
		cfg := parseLoopConfigOverride(raw)
		if !isLoopSubChainBody(cfg) {
			continue
		}
		if id := strings.TrimSpace(conv.String(cfg["body_id"])); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// nodeDefLoopConfig 节点定义里配置的循环（configuration.loop 且配置了 items_type 与循环体），没有时返回 nil。
func nodeDefLoopConfig(n *workflow.NodeDef) map[string]any {
	if n == nil || len(n.Configuration) == 0 {
		return nil
	}
	var cfg map[string]any
	if err := json.Unmarshal(n.Configuration, &cfg); err != nil {
		return nil
	}
	loop, ok := cfg[common.LoopConfigField].(map[string]any)
	if !ok || !isDefLoopConfig(loop) {
		return nil
	}
	return loop
}

// isDefLoopConfig 循环配置是否为节点定义方式：配置了循环数据类型 items_type 与循环体。
func isDefLoopConfig(raw any) bool {
	loop, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	return strings.TrimSpace(conv.String(loop["items_type"])) != "" && strings.TrimSpace(conv.String(loop["body_id"])) != ""
}

// isLoopSubChainBody 循环体是否为子链；节点定义方式没写 body_type 时默认子链。
func isLoopSubChainBody(loop map[string]any) bool {
	bodyType := strings.TrimSpace(conv.String(loop["body_type"]))
	if bodyType == "" && strings.TrimSpace(conv.String(loop["items_type"])) != "" {
		return true
	}
	return bodyType == common.LoopBodySubChain
}
