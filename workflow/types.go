// Package workflow 提供基于 rulego 规则链的持久化、组装和执行能力。
//
// 用户可以先注册可复用的节点配置和子链 DSL 到数据库，
// 然后按业务需要选取组件并定义连接关系，
// 系统自动生成完整的 rulego RuleChain JSON DSL 并执行。
package workflow

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
)

// ============================================================
// 错误定义
// ============================================================

var (
	// ErrNodeNotFound 节点未找到
	ErrNodeNotFound = fmt.Errorf("workflow: node not found")
	// ErrSubChainNotFound 子链未找到
	ErrSubChainNotFound = fmt.Errorf("workflow: sub chain not found")
	// ErrRootChainNotFound 根链未找到
	ErrRootChainNotFound = fmt.Errorf("workflow: root chain not found")
	// ErrRootChainEditConflict 保存根链草稿时编辑版本号已变化（其他页面先保存过），按乐观锁拒绝本次保存
	ErrRootChainEditConflict = fmt.Errorf("workflow: root chain edit conflict")
	// ErrRootChainCycle 根链沿引用关系向下会回到自己（循环引用），拒绝保存
	ErrRootChainCycle = fmt.Errorf("workflow: root chain cycle")
	// ErrProjectNotFound 项目未找到
	ErrProjectNotFound = fmt.Errorf("workflow: project not found")
	// ErrDSLBuildFailed DSL 组装失败
	ErrDSLBuildFailed = fmt.Errorf("workflow: dsl build failed")
	// ErrInvalidDSL 粘贴的 DSL 格式不正确，或引用了本项目没有的节点、子链
	ErrInvalidDSL = fmt.Errorf("workflow: invalid dsl")
	// ErrDSLNeedConfirm 粘贴的 DSL 和本项目的定义有差异，需要用户确认后才保存
	ErrDSLNeedConfirm = fmt.Errorf("workflow: dsl need confirm")
	// ErrEngineNotLoaded 引擎未加载
	ErrEngineNotLoaded = fmt.Errorf("workflow: engine not loaded")
	// ErrExecutionFailed 流程执行失败
	ErrExecutionFailed = fmt.Errorf("workflow: execution failed")
	// ErrReleaseNotFound 发布版本未找到
	ErrReleaseNotFound = fmt.Errorf("workflow: release not found")
	// ErrReleaseInUse 当前生产版本不允许删除（其他版本都已删除时除外，上级版本不算）
	ErrReleaseInUse = fmt.Errorf("workflow: current release in use, cannot delete while other releases exist")
	// ErrReleaseStable 稳定版本不允许删除（需先取消稳定标记）
	ErrReleaseStable = fmt.Errorf("workflow: stable release cannot be deleted, unmark stable first")
	// ErrReleaseHasChildren 还有子版本的版本不允许删除（需先删除全部子版本）
	ErrReleaseHasChildren = fmt.Errorf("workflow: release has sub versions, delete them first")
	// ErrRootChainHasReleases 根链存在发布记录，不允许删除
	ErrRootChainHasReleases = fmt.Errorf("workflow: root chain has releases, cannot delete")
	// ErrActivityNotFound activity 未找到
	ErrActivityNotFound = fmt.Errorf("workflow: activity not found")
	// ErrNodePublishedInRootChain 节点已被发布到根链（生产快照引用），禁止编辑/删除
	ErrNodePublishedInRootChain = fmt.Errorf("workflow: node already published in root chain, cannot edit or delete")
	// ErrNodeReferencedBySubChain 节点被子链引用，删除后子链执行会出错，禁止删除（管理员同样禁止）
	ErrNodeReferencedBySubChain = fmt.Errorf("workflow: node referenced by sub chain, cannot delete")
	// ErrSubChainReferencedByRootChain 子链被未停用的根链引用（直接或经嵌套子链），禁止删除/停用
	ErrSubChainReferencedByRootChain = fmt.Errorf("workflow: sub chain referenced by enabled root chain, cannot delete or disable")
	// ErrSubChainPublishedNeedConfirm 子链被根链的当前发布版本引用（直接或经嵌套子链），修改后需重新保存并发布根链才生效，需调用方确认后再保存
	ErrSubChainPublishedNeedConfirm = fmt.Errorf("workflow: sub chain referenced by published root chain, confirm required")
	// ErrSubChainCallsRootChain 子链里有调用根链的节点，禁止保存（子链不能引用根链，避免循环调用）
	ErrSubChainCallsRootChain = fmt.Errorf("子链不能调用根链")
	// ErrActivityPublishedInRootChain activity 已被发布到根链（生产快照引用），禁止编辑/删除
	ErrActivityPublishedInRootChain = fmt.Errorf("workflow: activity already published in root chain, cannot edit or delete")
)

// ============================================================
// Activity 大类型（Kind）
// ============================================================

const (
	// ActivityKindRedis 默认类型：通过依赖 Redis 的 MQ 远程监听方式访问 activity。
	ActivityKindRedis = "redis"
	// ActivityKindHTTP HTTP 直连类型：根据 HTTPConfig 直接发起 HTTP 请求访问 activity。
	ActivityKindHTTP = "http"
)

// ActivityHTTPConfig HTTP 类型 activity 的调用配置。
// 序列化为 ActivityDef.HTTPConfig 字符串存储。
type ActivityHTTPConfig struct {
	// Method HTTP 方法，如 GET/POST/PUT/DELETE，默认 POST
	Method string `json:"method,omitempty"`
	// URL 请求地址，支持 {{key}} 占位符，由测试入参或环境变量替换
	URL string `json:"url,omitempty"`
	// Headers 自定义请求头（key-value）
	Headers map[string]string `json:"headers,omitempty"`
	// BodyTemplate 请求体模板（支持 {{key}} 占位符），GET 等无 body 方法可留空
	BodyTemplate string `json:"body_template,omitempty"`
}

// ============================================================
// 核心数据定义
// ============================================================

// ProjectDef 项目定义。用于多项目隔离管理。
type ProjectDef struct {
	// Project 项目唯一标识
	Project string `json:"project"`
	// Name 项目名称
	Name string `json:"name"`
	// Description 项目描述
	Description string `json:"description,omitempty"`
	// Status 状态：1=启用，0=禁用
	Status int8 `json:"status"`
	// CreatedBy 项目创建者用户名；普通用户在已有项目列表中仅展示自己创建的项目。
	CreatedBy string `json:"created_by,omitempty"`
	// LogRetentionDays node / activity 运行日志保留天数，0 表示用全局配置；保存时不传（nil）表示不修改。
	LogRetentionDays *int `json:"log_retention_days,omitempty"`
	// SecretKeys 项目密钥列表（支持多个，每个含备注），仅用于页面保存（写入），
	// 通过 GetByID/List 查询时不返回，对外配置查询接口以任一匹配密钥鉴权。
	SecretKeys []SecretKeyItem `json:"secret_keys,omitempty"`
	// SecretKey 已废弃：单个项目密钥，请使用 SecretKeys。保留仅为向后兼容，不再使用。
	SecretKey string `json:"secret_key,omitempty"`
}

// SecretKeyItem 项目密钥项，支持一个项目配置多个密钥，并为每个密钥附加备注，
// 便于为不同账户分配不同密钥访问对外配置查询接口。
type SecretKeyItem struct {
	// Key 密钥明文（仅在保存/查询密钥接口中传递，列表接口不返回）
	Key string `json:"key"`
	// Remark 密钥备注，标识该密钥用途或所属账户
	Remark string `json:"remark,omitempty"`
}

// ProjectConfigSummary RootChain 概要信息（对外配置查询接口返回，避免泄露 DSL 详情）。
type ProjectConfigSummary struct {
	// ChainID 根链 ID
	ChainID string `json:"chain_id"`
	// Name 根链名称
	Name string `json:"name"`
	// Description 根链描述
	Description string `json:"description,omitempty"`
}

// ProjectConfigResponse 对外配置查询接口的返回结构。
// 传入正确的项目密钥后，返回该项目下的配置信息与可执行的 RootChains 列表，
// 但不包含 DSL 等敏感内容，避免整体配置泄密。
type ProjectConfigResponse struct {
	// Project 项目唯一标识
	Project string `json:"project"`
	// Name 项目名称
	Name string `json:"name"`
	// Description 项目描述
	Description string `json:"description,omitempty"`
	// EnvConfigs 项目下的环境配置列表（含环境变量/Redis/MySQL 连接信息）
	EnvConfigs []*EnvConfigDef `json:"env_configs,omitempty"`
	// RootChains 可执行的 RootChains 列表（仅概要信息）
	RootChains []*ProjectConfigSummary `json:"root_chains,omitempty"`
}

// NodeDef 节点定义，对应 rulego RuleNode。
// 每个 NodeDef 代表一个可复用的规则节点配置，可以被多个规则链引用。
// RefNodeInfo 引用了某个 activity 的 Node 信息（用于 Activities 列表展示改动影响面）。
// 由列表接口实时计算填充，不入库。
type RefNodeInfo struct {
	// NodeID 引用该 activity 的节点 ID
	NodeID string `json:"node_id"`
	// Name 节点名称
	Name string `json:"name,omitempty"`
	// Published 该节点自身是否已被发布到根链（当前生效版本）。
	// 为 true 表示修改该 activity 会直接影响线上流程，需谨慎。
	Published bool `json:"published"`
}

// PublishedRootChainRef 引用了某个节点（或 activity）并已发布的根链信息。
// 仅统计「当前生效」版本（is_current=true），历史版本不计入。
// 由列表接口按发布快照实时计算填充，不入库。
type PublishedRootChainRef struct {
	// ChainID 根链 ID
	ChainID string `json:"chain_id"`
	// Name 根链名称（发布时快照）
	Name string `json:"name,omitempty"`
	// Version 当前生效的发布版本号
	Version string `json:"version"`
}

// SubChainRef 子链引用简要信息，用于列表展示某记录被哪些子链引用。
type SubChainRef struct {
	// ChainID 子链 ID
	ChainID string `json:"chain_id"`
	// Name 子链名称
	Name string `json:"name,omitempty"`
}

type NodeDef struct {
	// Project 所属项目，用于多项目隔离
	Project string `json:"project"`
	// NodeID 节点唯一标识（同一 project 内唯一），对应 rulego RuleNode.Id
	NodeID string `json:"node_id"`
	// Namespace 命名空间，用于按模块归类 Node 并支持前端过滤查询（仅作标签，无路由作用）
	Namespace string `json:"namespace,omitempty"`
	// Name 节点名称
	Name string `json:"name"`
	// Type 节点类型，如 jsFilter/jsTransform/log/restApiCall 等
	Type string `json:"type"`
	// DebugMode 调试模式
	DebugMode bool `json:"debug_mode"`
	// Configuration 节点配置，JSON 格式
	Configuration json.RawMessage `json:"configuration"`
	// AdditionalInfo 附加信息，JSON 格式
	AdditionalInfo json.RawMessage `json:"additional_info,omitempty"`
	// Params 节点参数定义（入参），JSON 数组格式，如 [{"key":"url","label":"请求URL","type":"string","required":true}]
	Params json.RawMessage `json:"params,omitempty"`
	// Outputs 节点返回值定义（出参），描述执行该节点后能得到哪些值，供下游节点引用。
	// 格式如 [{"key":"name","label":"用户名","type":"string","description":"查询出的用户名称"}]
	// 注意：不使用 omitempty，否则空数组/空值会被 json 序列化跳过，导致保存后读取不到、编辑回显丢失。
	Outputs json.RawMessage `json:"outputs"`
	// Kind 节点分类：condition（查询获取类）/ action（策略执行类）
	// condition 类节点可在连接中选择 True/False 分支，action 类仅 Success/Failure
	Kind string `json:"kind,omitempty"`
	// Category 节点分类，便于组织和筛选
	Category string `json:"category,omitempty"`
	// Tags 标签多选，便于组织和筛选（与 activities 一致）
	Tags []string `json:"tags,omitempty"`
	// Description 节点描述
	Description string `json:"description,omitempty"`
	// Status 状态：1=启用，0=禁用
	Status int8 `json:"status"`
	// Version 版本号
	Version string `json:"version,omitempty"`
	// NodeHeartbeats node 内各 activity 的心跳存活信息（管理端收集器实时计算，不入库）。
	// 仅当列表接口传入 env 参数时填充，用于前端在 node 名称后显示聚合心跳图标，
	// 以及悬停 pop 层展示每个 activity 的心跳状态。
	NodeHeartbeats []*NodeActivityHeartbeat `json:"node_heartbeats,omitempty"`
	// PublishedInRootChain 节点是否已被发布到根链（含子链传递引用），为 true 时禁止编辑/删除。
	// 由列表接口按发布快照实时计算填充，不入库。
	PublishedInRootChain bool `json:"published_in_root_chain,omitempty"`
	// PublishedRootChains 引用了该节点且已发布（当前生效版本）的根链明细列表，含 ID、名称与版本号。
	// 由列表接口按发布快照实时计算填充，不入库；
	// 前端据此给出节点禁止删除的原因；列表「Root 引用」列见 RootChainRefs。
	PublishedRootChains []*PublishedRootChainRef `json:"published_root_chains,omitempty"`
	// RootChainRefs 引用了该节点的全部根链（已发布 + 草稿，含子链嵌套传递引用），含最新版本号与是否已发布。
	// 由列表接口实时计算填充，不入库；前端据此展示 Nodes 列表「Root 引用」列。
	RootChainRefs []*RootChainUsageRef `json:"root_chain_refs,omitempty"`
	// RefSubChains 直接引用了该节点的子链列表（按当前子链配置，含已禁用的子链）。
	// 由列表接口实时计算填充，不入库；前端据此禁用节点删除按钮。
	RefSubChains []*SubChainRef `json:"ref_sub_chains,omitempty"`
	// HasSwitchCondition 节点是否配置了路由条件 switch_condition，为 true 表示该节点带路由分支功能。
	// 由列表/详情接口按节点配置实时计算填充，不入库。
	HasSwitchCondition bool `json:"has_switch_condition,omitempty"`
	// ParamBriefs 参数定义摘要（仅 key + 显示名），节点列表接口裁掉 params 后用它展示参数数与明细，不入库。
	ParamBriefs []*NodeFieldBrief `json:"param_briefs,omitempty"`
	// OutputBriefs 返回值定义摘要（仅 key + 显示名），节点列表接口裁掉 outputs 后用它展示返回值数与明细，不入库。
	OutputBriefs []*NodeFieldBrief `json:"output_briefs,omitempty"`
	// ParamOptionGroups 有多组可选值的参数（参数 key -> 组），实时算出，不入库；编排页先选组再选值。
	ParamOptionGroups map[string][]OptionGroup `json:"param_option_groups,omitempty"`
	// ParamOptions 参数可选值（参数 key -> 可选值），由节点引用的 Activity 参数定义实时算出，不入库；编排页据此把固定值输入框换成下拉。
	ParamOptions map[string][]string `json:"param_options,omitempty"`
}

// NodeFieldBrief 节点参数 / 返回值定义的精简信息，供列表展示。
type NodeFieldBrief struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
}

// NodeFieldBriefs 从节点参数定义 / 返回值定义的 JSON（数组，或历史上以字符串存放的数组）中提取 key + 显示名。
// 解析失败或为空时返回 nil。
func NodeFieldBriefs(raw json.RawMessage) []*NodeFieldBrief {
	if len(raw) == 0 {
		return nil
	}
	data := []byte(raw)
	var s string
	if json.Unmarshal(data, &s) == nil {
		data = []byte(s)
	}
	var items []struct {
		Key   string `json:"key"`
		Name  string `json:"name"`
		Label string `json:"label"`
	}
	if err := json.Unmarshal(data, &items); err != nil || len(items) == 0 {
		return nil
	}
	briefs := make([]*NodeFieldBrief, 0, len(items))
	for _, it := range items {
		key := it.Key
		if key == "" {
			key = it.Name
		}
		briefs = append(briefs, &NodeFieldBrief{Key: key, Label: it.Label})
	}
	return briefs
}

// HasSwitchConditionExpr 判断节点是否配置了路由条件 switch_condition（非空即表示带路由功能）。
// 路由条件由 custom/Activity 与 custom/CondSwitch 两类节点共用，
// 落库于 configuration.node_config.switch_condition，执行后按返回值路由分支。
func (n *NodeDef) HasSwitchConditionExpr() bool {
	if n == nil || len(n.Configuration) == 0 {
		return false
	}
	// 仅 Activity 与 CondSwitch 支持路由分支
	if n.Type != common.ActivityNodeTypeName && n.Type != common.CondSwitchNodeTypeName {
		return false
	}
	var cfg struct {
		NodeConfig struct {
			SwitchCondition string `json:"switch_condition"`
		} `json:"node_config"`
	}
	if err := json.Unmarshal(n.Configuration, &cfg); err != nil {
		return false
	}
	return strings.TrimSpace(cfg.NodeConfig.SwitchCondition) != ""
}

// NodeActivityHeartbeat node 内单个 activity 的心跳存活信息（带 activity 标识）。
type NodeActivityHeartbeat struct {
	// ActNamespace 活动命名空间
	ActNamespace string `json:"act_namespace"`
	// ActName 活动名称
	ActName string `json:"act_name"`
	// Ratio 最近 1 分钟心跳存活比例 [0,1]
	Ratio float64 `json:"ratio"`
	// Count 最近 1 分钟实际心跳次数
	Count int `json:"count"`
}

// SubChainDef 子规则链定义。
// 存储完整的 rulego SubChain DSL JSON，可被 RootChain 或其他子链通过 flow 节点引用。
// SubChain 的编排方式与 RootChain 一致（节点 + 连接），区别在于 ChainID 自动生成（如 F000012），
// 且 SubChain 不允许再嵌套引用其他 SubChain（避免循环引用和加载顺序问题）。
type SubChainDef struct {
	// Project 所属项目，用于多项目隔离
	Project string `json:"project"`
	// ChainID 子链唯一标识（同一 project 内唯一）
	ChainID string `json:"chain_id"`
	// Name 子链名称
	Name string `json:"name"`
	// Description 子链描述
	Description string `json:"description,omitempty"`
	// Kind 子链大类，按有无返回值定义自动判断：有=condition（查询获取），没有=action（策略执行）。
	// 只读：从库里读出时由 DSLJSON 算出，不入库，传入的值会被忽略；仅用于展示与流程图配色。
	Kind string `json:"kind,omitempty"`
	// DSLJSON 完整的 rulego SubChainRuleChain DSL JSON
	DSLJSON string `json:"dsl_json"`
	// Status 状态：1=启用，0=禁用
	Status int8 `json:"status"`
	// SubChainIDs 引用的子链 ID 列表（逗号分隔），用于溯源（仅当本子链本身被嵌套编排时）
	SubChainIDs string `json:"sub_chain_ids,omitempty"`
	// NodeIDs 引用的节点 ID 列表（逗号分隔），用于溯源
	NodeIDs string `json:"node_ids,omitempty"`
	// ConnectionsData 连接关系 JSON（[]ConnectionDef），方便查看/修改
	ConnectionsData string `json:"connections_data,omitempty"`
	// NodeParamOverrides 节点实例参数覆盖值 JSON，保存后可在下次编辑时恢复
	NodeParamOverrides string `json:"node_param_overrides,omitempty"`
	// NodeSwitchOverrides 每节点 switch_condition 覆盖 JSON（map[instanceId]expr），仅本链生效，不影响节点定义
	NodeSwitchOverrides string `json:"node_switch_overrides,omitempty"`
	// NodeNameOverrides 每节点实例名称覆盖 JSON（map[instanceId]name），仅本链生效，不影响节点定义
	NodeNameOverrides string `json:"node_name_overrides,omitempty"`
	// NodeCollapseOverrides 每节点实例参数配置区收起状态 JSON（map[instanceId]bool，true=收起），仅前端展示用
	NodeCollapseOverrides string `json:"node_collapse_overrides,omitempty"`
	// PublishedRootChains 引用了该子链（含子链嵌套传递引用）且已发布（当前生效版本）的根链明细列表。
	// 由列表接口按发布快照实时计算填充，不入库；前端据此禁用子链删除按钮。
	PublishedRootChains []*PublishedRootChainRef `json:"published_root_chains,omitempty"`
	// RootChainRefs 引用了该子链（含子链嵌套传递引用）的全部根链，标明已发布还是仅草稿引用。
	// 由列表接口实时计算填充，不入库；用于 SubChains 列表「Root 引用」列展示。
	RootChainRefs []*RootChainUsageRef `json:"root_chain_refs,omitempty"`
	// MustInputParams 必须输入的参数列表（从 DSL 中 {{arguments.xxx}} 引用解析，不入库）
	MustInputParams []string `json:"must_input_params"`
	// CreatedAt、UpdatedAt 创建和最近保存时间，读库时填充，仅用于展示
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// RootChainUsageRef 引用某条记录（节点 / 子链 / activity / 根链）的根链信息，用于列表「Root 引用」列展示。
type RootChainUsageRef struct {
	// ChainID 根链 ID
	ChainID string `json:"chain_id"`
	// Name 根链名称（优先取根链当前名称）
	Name string `json:"name,omitempty"`
	// Published true=当前生效发布版本引用了该记录（已发布）；false=只在根链草稿里引用（草稿）
	Published bool `json:"published"`
	// EffectiveVersion 根链当前生效的版本号，没有生效版本时为空
	EffectiveVersion string `json:"effective_version,omitempty"`
}

// RootChainDef 根规则链定义。
// 存储组装后的 rulego RootChain DSL JSON，可直接用于创建 rulego 引擎。
type RootChainDef struct {
	// Project 所属项目，用于多项目隔离
	Project string `json:"project"`
	// ChainID 根链唯一标识（系统生成，形如 R000001，基于自增主键）
	ChainID string `json:"chain_id"`
	// ChainKey 根链业务键（全局唯一），用户可自定义，与 ChainID 均可用于调用主链
	ChainKey string `json:"chain_key,omitempty"`
	// Name 根链名称
	Name string `json:"name"`
	// Description 根链描述
	Description string `json:"description,omitempty"`
	// DSLJSON 组装后的完整 rulego RootChain DSL JSON
	DSLJSON string `json:"dsl_json"`
	// Status 状态：1=启用，0=禁用
	Status int8 `json:"status"`
	// NodeIDs 引用的节点 ID 列表（逗号分隔），用于溯源
	NodeIDs string `json:"node_ids,omitempty"`
	// SubChainIDs 引用的子链 ID 列表（逗号分隔），用于溯源
	SubChainIDs string `json:"sub_chain_ids,omitempty"`
	// ConnectionsData 连接关系 JSON（[]ConnectionDef），方便查看/修改
	ConnectionsData string `json:"connections_data,omitempty"`
	// NodeParamOverrides 节点实例参数覆盖值 JSON，保存后可在下次编辑时恢复
	NodeParamOverrides string `json:"node_param_overrides,omitempty"`
	// NodeSwitchOverrides 每节点 switch_condition 覆盖 JSON（map[instanceId]expr），仅本链生效，不影响节点定义
	NodeSwitchOverrides string `json:"node_switch_overrides,omitempty"`
	// NodeNameOverrides 每节点实例名称覆盖 JSON（map[instanceId]name），仅本链生效，不影响节点定义
	NodeNameOverrides string `json:"node_name_overrides,omitempty"`
	// NodeCollapseOverrides 每节点实例参数配置区收起状态 JSON（map[instanceId]bool，true=收起），仅前端展示用
	NodeCollapseOverrides string `json:"node_collapse_overrides,omitempty"`
	// NodeMockOverrides 每节点实例 Mock 配置 JSON（map[instanceId]nodemock.Config），只在草稿调试执行时使用，不进入发布版本
	NodeMockOverrides string `json:"node_mock_overrides,omitempty"`
	// RootResponses 根节点返回值定义 JSON（[]RootResponseItem），执行结束后据此生成返回结构。
	// 同时会注入 DSL 的 ruleChain.additionalInfo.root_responses，发布快照随 dsl_json 一起携带。
	RootResponses string `json:"root_responses,omitempty"`
	// EditVersion 草稿编辑版本号：每次保存加 1，编排页保存时带回打开时的值，用于发现并发编辑覆盖
	EditVersion int `json:"edit_version"`
	// CreatedAt、UpdatedAt 创建和最近保存时间，读库时填充，仅用于展示
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// BaseEditVersion 本次保存所基于的编辑版本号（仅写库时使用，不返回）：非 nil 时按乐观锁校验，不一致返回 ErrRootChainEditConflict
	BaseEditVersion *int `json:"-"`
	// HasReleases 是否存在发布记录（存在时不允许删除该根链）
	HasReleases bool `json:"has_releases"`
	// EffectiveVersion 当前生效的发布版本号，没有生效版本时为空；由列表接口填充，不入库
	EffectiveVersion string `json:"effective_version,omitempty"`
	// MustInputParams 必须输入的参数列表
	MustInputParams []string `json:"must_input_params"`
	// RootChainRefs 引用了该根链的其他根链（经调用根链节点或循环体，含子链里的调用），标明已发布还是仅草稿引用。
	// 由列表接口实时计算填充，不入库；用于 RootChains 列表「Root 引用」列展示。
	RootChainRefs []*RootChainUsageRef `json:"root_chain_refs,omitempty"`
}

// RootChainCallSignature 根链当前发布版本的调用签名，供「调用根链节点」生成参数与返回值。
type RootChainCallSignature struct {
	// ChainID 根链 ID
	ChainID string `json:"chain_id"`
	// ChainKey 根链业务键
	ChainKey string `json:"chain_key"`
	// Name 根链名称（发布时快照）
	Name string `json:"name"`
	// Version 当前发布版本号
	Version string `json:"version"`
	// Arguments 调用该根链需要传入的入参定义（发布 DSL 及其子链中所有 {{arguments.xxx}}），格式同返回值定义：key / label / type
	Arguments []RootResponseItem `json:"arguments"`
	// Responses 该根链的返回值定义（发布快照）
	Responses []RootResponseItem `json:"responses"`
}

// SubChainCallSignature 子链的调用签名：编排里把子链实例当作普通节点时，参数取 Arguments，返回值取 Responses。
type SubChainCallSignature struct {
	// ChainID 子链 ID
	ChainID string `json:"chain_id"`
	// Name 子链名称
	Name string `json:"name"`
	// Arguments 子链需要的入参定义（子链及与它共用入参的下级子链里所有 {{arguments.xxx}}），格式同返回值定义：key / label / type
	Arguments []RootResponseItem `json:"arguments"`
	// Responses 子链返回值定义（子链 DSL 的 additionalInfo.root_responses）
	Responses []RootResponseItem `json:"responses"`
}

// ParamInputDef 参数输入节点的一个参数定义（编排时动态配置，字段与根节点返回值定义一致）。
type ParamInputDef struct {
	// Key 字段名
	Key string `json:"key"`
	// Label 名称（中文名/说明，选填）
	Label string `json:"label,omitempty"`
	// Type 转换类型（string/int64/float64/bool/slice/map/formula），空表示不转换
	Type string `json:"type,omitempty"`
	// Value 默认值：来源取不到值（为空）时使用，可为固定值或 {{...}} 表达式
	Value string `json:"value,omitempty"`
	// Description 参数说明（旧数据字段，新数据用 Label）
	Description string `json:"description,omitempty"`
}

// RootChainReleaseDef 根链发布版本定义。
// 每次发布将根链草稿快照为一个不可变版本，生产环境使用 IsCurrent=true 的版本。
// 发布记录只增不改，保留完整历史以便回滚。
type RootChainReleaseDef struct {
	// Project 所属项目
	Project string `json:"project"`
	// ChainID 根链 ID
	ChainID string `json:"chain_id"`
	// Version 发布版本号：从草稿发布的主版本从 1 递增；编辑发布版本得到子版本（30.1、30.1.2）。比较先后用 CompareReleaseVersion
	Version string `json:"version"`
	// Name 根链名称（发布时快照）
	Name string `json:"name"`
	// Description 根链描述（发布时快照）
	Description string `json:"description,omitempty"`
	// DSLJSON 发布时的完整 rulego RootChain DSL JSON 快照
	DSLJSON string `json:"dsl_json"`
	// NodeIDs 引用的节点 ID 列表（逗号分隔），用于溯源
	NodeIDs string `json:"node_ids,omitempty"`
	// SubChainIDs 引用的子链 ID 列表（逗号分隔），用于溯源
	SubChainIDs string `json:"sub_chain_ids,omitempty"`
	// ConnectionsData 连接关系 JSON（[]ConnectionDef）
	ConnectionsData string `json:"connections_data,omitempty"`
	// NodeParamOverrides 节点实例参数覆盖值 JSON
	NodeParamOverrides string `json:"node_param_overrides,omitempty"`
	// NodeSwitchOverrides 每节点 switch_condition 覆盖 JSON（map[instanceId]expr），仅本链生效，不影响节点定义
	NodeSwitchOverrides string `json:"node_switch_overrides,omitempty"`
	// NodeNameOverrides 每节点实例名称覆盖 JSON（map[instanceId]name），仅本链生效，不影响节点定义
	NodeNameOverrides string `json:"node_name_overrides,omitempty"`
	// NodeCollapseOverrides 每节点实例参数配置区收起状态 JSON（map[instanceId]bool，true=收起），仅前端展示用
	NodeCollapseOverrides string `json:"node_collapse_overrides,omitempty"`
	// RootResponses 根节点返回值定义 JSON（[]RootResponseItem），发布时快照，回滚后随之恢复
	RootResponses string `json:"root_responses,omitempty"`
	// IsCurrent 是否为生产环境当前使用的版本
	IsCurrent bool `json:"is_current"`
	// IsStable 是否标记为线上稳定版本（出问题时优先回退到稳定版本）
	IsStable bool `json:"is_stable"`
	// StableNote 稳定版本备注（选填，如上线时间、验证情况）
	StableNote string `json:"stable_note,omitempty"`
	// IsEditing 是否编辑中：直接保存过修改、还没有重新发布，此时不能设为生效或标记稳定
	IsEditing bool `json:"is_editing"`
	// PublishedAt 发布时间；编辑中的版本为最后保存时间
	PublishedAt time.Time `json:"published_at"`
}

// ============================================================
// 环境配置
// ============================================================

// EnvVar 环境变量（key-value 形式）。
// 用于在不同环境下注入不同的环境级配置（如账号、token、开关）。
type EnvVar struct {
	// Key 变量名
	Key string `json:"key"`
	// Value 变量值
	Value string `json:"value"`
	// Desc 变量说明（可选）
	Desc string `json:"desc,omitempty"`
}

// RedisConfig 不同环境下的 Redis 连接配置。
type RedisConfig struct {
	// Addr Redis 地址，如 127.0.0.1:6379
	Addr string `json:"addr"`
	// Password 密码（可选）
	Password string `json:"password,omitempty"`
	// DB 数据库序号
	DB int `json:"db"`
	// Username 用户名（Redis 6+ ACL，可选）
	Username string `json:"username,omitempty"`
	// WorkerAddr worker 侧使用的 Redis 地址（可选，如内网地址 10.0.0.1:6379）。
	// 流程服务自身（投递、心跳监听、节点日志、测试连接）始终用 Addr；
	// 对外 redis-config 接口返回给 worker 时，若 WorkerAddr 非空则用它替换 Addr。
	// 两个地址必须指向同一个 Redis 实例。
	WorkerAddr string `json:"worker_addr,omitempty"`
	// LogCollectDisabled 关闭本服务对该 Redis 的日志收集（默认 false 即开启）。
	// 关闭后流程服务不再消费 worker 上报到该 Redis 的 activity/node 日志（心跳照常统计），
	// 用于多套服务配置了同一个 Redis 时，人为指定只由该收的一方收集。
	LogCollectDisabled bool `json:"log_collect_disabled,omitempty"`
}

// ForWorker 返回 worker 侧使用的 Redis 配置副本：WorkerAddr 非空时用它替换 Addr，否则原样返回副本。
func (c *RedisConfig) ForWorker() *RedisConfig {
	if c == nil {
		return nil
	}
	cp := *c
	if addr := strings.TrimSpace(c.WorkerAddr); addr != "" {
		cp.Addr = addr
	}
	return &cp
}

// MySQLConfig 不同环境下的 MySQL 连接配置。
type MySQLConfig struct {
	// Host 主机
	Host string `json:"host"`
	// Port 端口
	Port int `json:"port"`
	// User 用户名
	User string `json:"user"`
	// Password 密码
	Password string `json:"password"`
	// DBName 数据库名
	DBName string `json:"db_name"`
	// DSN 完整 DSN（若填写则优先使用，忽略上面的拆分字段）
	DSN string `json:"dsn,omitempty"`
	// Params 额外连接参数，如 charset=utf8mb4&parseTime=True（可选）
	Params string `json:"params,omitempty"`
}

// AlertChannelFeishu 飞书自定义机器人告警通道。
const AlertChannelFeishu = "feishu"

// EnvAlertConfig 环境级告警配置。
// 后台以 JSON 字符串存库（wf_env_configs.alert_config），在环境配置页面的「告警设置」中维护。
// 每次巡检先扫描开启了告警的环境，再按各自配置（通道 / 机器人地址 / 阈值 / 提醒间隔）发送告警，
// 未配置的项回落到全局配置（custom.normal.activity_offline_alert_*）。
type EnvAlertConfig struct {
	// Enabled 该环境是否开启告警。false 时不做任何离线判定与发送（测试环境应保持关闭）。
	Enabled bool `json:"enabled"`
	// Channel 告警通道，目前支持 AlertChannelFeishu（飞书自定义机器人）；为空按 feishu 处理。
	Channel string `json:"channel,omitempty"`
	// Webhook 该环境专属的机器人 Webhook 地址。
	// 为空时回落到全局配置 custom.normal.feishu_alert_webhook（即所有环境共用同一个群）。
	Webhook string `json:"webhook,omitempty"`
	// ThresholdSec 心跳中断超过该秒数判定离线；nil 或 <=0 用全局阈值。
	ThresholdSec *int `json:"threshold_seconds,omitempty"`
	// RemindMinutes 持续离线时的重复提醒间隔（分钟）；nil 用全局配置，显式 0 表示只提醒一次。
	RemindMinutes *int `json:"remind_minutes,omitempty"`
}

// AlertEnabled 返回该环境是否开启告警（配置为空时视为关闭）。
func (c *EnvAlertConfig) AlertEnabled() bool {
	return c != nil && c.Enabled
}

// EffectiveChannel 返回生效的告警通道（未指定时按飞书处理）。
func (c *EnvAlertConfig) EffectiveChannel() string {
	if c == nil || c.Channel == "" {
		return AlertChannelFeishu
	}
	return c.Channel
}

// EnvConfigDef 环境配置定义。
// 挂在某个 project 下，按 EnvName 区分多个环境（如 dev/test/prod）。
// 每个环境可配置环境变量、Redis、MySQL 连接信息，供后续使用。
type EnvConfigDef struct {
	// Project 所属项目
	Project string `json:"project"`
	// EnvName 环境名（同一 project 内唯一），如 dev/test/prod
	EnvName string `json:"env_name"`
	// Description 环境描述
	Description string `json:"description,omitempty"`
	// EnvVars 环境变量列表（key-value）
	EnvVars []EnvVar `json:"env_vars,omitempty"`
	// RedisConfig Redis 连接配置
	RedisConfig *RedisConfig `json:"redis_config,omitempty"`
	// MySQLConfig MySQL 连接配置
	MySQLConfig *MySQLConfig `json:"mysql_config,omitempty"`
	// AlertConfig 该环境的告警配置（后台以 JSON 存库，页面上可配置）。
	// 逐环境开关，用于屏蔽测试/开发环境：只有开启的环境才会对其下 activity 做离线判定并告警。
	// nil 或 Enabled=false 表示不告警（缺省关闭，需人工开启）。
	AlertConfig *EnvAlertConfig `json:"alert_config,omitempty"`
	// CreatedAt 创建时间
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 更新时间
	UpdatedAt time.Time `json:"updated_at"`
}

// MaskedSecret 接口返回环境配置时，已设置的密码 / DSN 用它代替；保存时原样传回表示「沿用库里的值」。
const MaskedSecret = "******"

func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	return MaskedSecret
}

// MaskSecrets 返回脱敏副本：Redis / MySQL 密码和 MySQL DSN（含密码）替换为 MaskedSecret，供管理后台与对外配置接口展示。
func (c *EnvConfigDef) MaskSecrets() *EnvConfigDef {
	if c == nil {
		return nil
	}
	cp := *c
	if c.RedisConfig != nil {
		rc := *c.RedisConfig
		rc.Password = maskSecret(rc.Password)
		cp.RedisConfig = &rc
	}
	if c.MySQLConfig != nil {
		mc := *c.MySQLConfig
		mc.Password = maskSecret(mc.Password)
		mc.DSN = maskSecret(mc.DSN)
		cp.MySQLConfig = &mc
	}
	return &cp
}

// RestoreMaskedSecrets 把 c 中仍为 MaskedSecret 的字段还原为 existing 里的真实值（existing 为空时置空），
// 用于保存脱敏后回传的配置时不把 "******" 写进库。
// 连接目标（地址、用户名）改了时不还原、置空，要求重新输入密码：
// 否则把地址改成自己控制的机器再点「测试连接」/保存，就能把真实密码发过去。
func (c *EnvConfigDef) RestoreMaskedSecrets(existing *EnvConfigDef) {
	if c == nil {
		return
	}
	if c.RedisConfig != nil && c.RedisConfig.Password == MaskedSecret {
		c.RedisConfig.Password = ""
		if existing != nil && existing.RedisConfig != nil &&
			existing.RedisConfig.Addr == c.RedisConfig.Addr && existing.RedisConfig.Username == c.RedisConfig.Username {
			c.RedisConfig.Password = existing.RedisConfig.Password
		}
	}
	if c.MySQLConfig != nil {
		if c.MySQLConfig.Password == MaskedSecret {
			c.MySQLConfig.Password = ""
			if existing != nil && existing.MySQLConfig != nil &&
				existing.MySQLConfig.Host == c.MySQLConfig.Host && existing.MySQLConfig.Port == c.MySQLConfig.Port &&
				existing.MySQLConfig.User == c.MySQLConfig.User {
				c.MySQLConfig.Password = existing.MySQLConfig.Password
			}
		}
		if c.MySQLConfig.DSN == MaskedSecret {
			c.MySQLConfig.DSN = ""
			if existing != nil && existing.MySQLConfig != nil {
				c.MySQLConfig.DSN = existing.MySQLConfig.DSN
			}
		}
	}
}

// EnvConfigStore 环境配置仓储接口。
type EnvConfigStore interface {
	// Upsert 创建或更新环境配置（按 project + env_name 冲突时更新）
	Upsert(ctx context.Context, def *EnvConfigDef) error
	// GetByName 按项目+环境名查询
	GetByName(ctx context.Context, project, envName string) (*EnvConfigDef, error)
	// ListByProject 列出指定项目下所有环境配置
	ListByProject(ctx context.Context, project string) ([]*EnvConfigDef, error)
	// Delete 删除环境配置（按 project + env_name）
	Delete(ctx context.Context, project, envName string) error
}

// ConnectionDef 连接关系定义，对应 rulego NodeConnection。
type ConnectionDef struct {
	// FromID 源节点 ID
	FromID string `json:"from_id"`
	// ToID 目标节点 ID
	ToID string `json:"to_id"`
	// Type 连接类型，如 "Success"/"Failure"/"True"/"False"
	Type string `json:"type"`
	// Label 连接标签（可选）
	Label string `json:"label,omitempty"`
}

// 根节点返回值定义的转换类型（与节点参数/返回值的类型转换保持一致）。
const (
	// RootResponseTypeRaw 不转换，原样返回取到的值
	RootResponseTypeRaw = ""
	// RootResponseTypeString 转为字符串
	RootResponseTypeString = "string"
	// RootResponseTypeInt64 转为整数
	RootResponseTypeInt64 = "int64"
	// RootResponseTypeFloat64 转为浮点数
	RootResponseTypeFloat64 = "float64"
	// RootResponseTypeBool 转为布尔
	RootResponseTypeBool = "bool"
	// RootResponseTypeSlice 转为数组（字符串按 JSON 解析）
	RootResponseTypeSlice = "slice"
	// RootResponseTypeMap 转为对象（字符串按 JSON 解析）
	RootResponseTypeMap = "map"
	// RootResponseTypeFormula 表达式：由表达式引擎计算，此处不做转换
	RootResponseTypeFormula = "formula"
)

// RootResponseItem 根节点返回值定义项（根链级别的返回结构定义）。
//
// 背景：流程执行完返回 FlowContext，其中 Responses（根节点返回值）此前一直为空，
// 调用方只能从 Steps 里自行翻找各节点的入参与返回值。通过本定义在编排页配置返回结构：
// 每个字段指定「取值来源」（可引用链上任意节点的 arguments / responses）与「转换类型」，
// 执行结束后按定义把占位符替换为真实值、转换后写入 FlowContext.Responses 返回。
type RootResponseItem struct {
	// Key 返回字段的键名（必填）
	Key string `json:"key"`
	// Label 字段中文名/说明（选填，便于阅读）
	Label string `json:"label,omitempty"`
	// Type 转换类型，见 RootResponseType* 常量；空表示不转换
	Type string `json:"type,omitempty"`
	// Value 取值来源：
	//   - 引用形式：{{steps.<节点实例ID>.arguments.<key>}} / {{steps.<节点实例ID>.responses.<key>}}；
	//     也支持 {{steps.<id>.responses}} 取整个返回值、{{arguments.<key>}} 取出参、{{<key>}} 简写。
	//   - 固定值：不含占位符时按字面量（再按 Type 转换）。
	Value string `json:"value,omitempty"`
	// Required 该字段是否必填（仅定义元信息，运行期按 Type 转换后写入；供编排/调用方校验）
	Required bool `json:"required,omitempty"`
	// Description 字段说明（选填）
	Description string `json:"description,omitempty"`
}

// BuildRequest 组装根链请求。
type BuildRequest struct {
	// Project 所属项目
	Project string `json:"project"`
	// ChainID 目标根链 ID（可选，不填则自动生成形如 R000001）
	ChainID string `json:"chain_id,omitempty"`
	// ChainKey 业务键（可选）：全局唯一，不填则自动生成；与 ChainID 均可用于调用主链
	ChainKey string `json:"chain_key,omitempty"`
	// ChainName 目标根链名称
	ChainName string `json:"chain_name"`
	// Description 根链描述
	Description string `json:"description,omitempty"`
	// NodeIDs 需要包含的节点 ID 列表
	NodeIDs []string `json:"node_ids"`
	// SubChainIDs 需要包含的子链 ID 列表
	SubChainIDs []string `json:"sub_chain_ids,omitempty"`
	// Connections 节点间的连接关系
	Connections []ConnectionDef `json:"connections"`
	// DebugMode 是否开启调试模式
	DebugMode bool `json:"debug_mode,omitempty"`
	// Configuration 根链级别配置
	Configuration json.RawMessage `json:"configuration,omitempty"`
	// FirstNodeIndex 第一个节点的索引，默认为 0
	FirstNodeIndex int `json:"first_node_index,omitempty"`
	// NodeParamOverrides 节点实例参数覆盖，key=nodeID, value=覆盖的配置键值对
	// 例: {"N000001": {"url": "https://real-api.example.com", "timeout": 30}}
	NodeParamOverrides map[string]map[string]interface{} `json:"node_param_overrides,omitempty"`
	// NodeSwitchOverrides 每节点 switch_condition 覆盖，key=node 实例 instanceId，value=路由表达式
	NodeSwitchOverrides map[string]string `json:"node_switch_overrides,omitempty"`
	// NodeNameOverrides 每节点实例名称覆盖，key=node 实例 instanceId，value=节点显示名称
	NodeNameOverrides map[string]string `json:"node_name_overrides,omitempty"`
	// NodeCollapseOverrides 每节点实例参数配置区收起状态，key=node 实例 instanceId，value=true 表示收起
	NodeCollapseOverrides map[string]bool `json:"node_collapse_overrides,omitempty"`
	// NodeMockOverrides 每节点实例 Mock 配置，key=node 实例 instanceId；只在草稿调试执行且打开「使用 Mock」时生效
	NodeMockOverrides map[string]*nodemock.Config `json:"node_mock_overrides,omitempty"`
	// RootResponses 根节点返回值定义：执行结束后按此结构从各节点取值并写入 FlowContext.Responses。
	// 可引用链上任意节点的 arguments / responses（不要求是上游）。
	RootResponses []RootResponseItem `json:"root_responses,omitempty"`
	// ExecTimeoutSeconds 根链最长执行时间（秒）：写入 DSL ruleChain.additionalInfo.exec_timeout_seconds，
	// 执行超过该时间流程停止并返回超时错误。0 表示未配置，按默认 3600 秒；允许 1 ~ 86400。
	ExecTimeoutSeconds int `json:"exec_timeout_seconds,omitempty"`
	// BaseEditVersion 编排页打开根链时拿到的 edit_version：传了就按乐观锁校验，与库里不一致时拒绝保存；
	// 不传（旧页面、其他调用方、用户确认强制覆盖）则不校验。
	BaseEditVersion *int `json:"base_edit_version,omitempty"`
	// BaseRelease 编辑发布版本时的来源版本：没改的节点和子链沿用它的快照内容；保存草稿时为空
	BaseRelease *RootChainReleaseDef `json:"-"`
}

// BuildSubChainRequest 编排方式组装子链请求。
// 子链的编排方式与 RootChain 完全一致（节点 + 连接 + 可选嵌套子链引用），
// 区别仅在于 ChainID 为空时自动生成（如 F000012）。
type BuildSubChainRequest struct {
	// Project 所属项目
	Project string `json:"project"`
	// ChainID 子链 ID（可选，创建时为空则自动生成，如 F000012）
	ChainID string `json:"chain_id,omitempty"`
	// ChainName 子链名称
	ChainName string `json:"chain_name"`
	// Description 子链描述
	Description string `json:"description,omitempty"`
	// NodeIDs 需要包含的节点 ID 列表
	NodeIDs []string `json:"node_ids"`
	// SubChainIDs 需要嵌套引用的子链 ID 列表（可选）
	SubChainIDs []string `json:"sub_chain_ids,omitempty"`
	// Connections 节点/子链间的连接关系
	Connections []ConnectionDef `json:"connections"`
	// DebugMode 是否开启调试模式
	DebugMode bool `json:"debug_mode,omitempty"`
	// Configuration 子链级别配置
	Configuration json.RawMessage `json:"configuration,omitempty"`
	// FirstNodeIndex 第一个节点的索引，默认为 0
	FirstNodeIndex int `json:"first_node_index,omitempty"`
	// NodeParamOverrides 节点实例参数覆盖，key=nodeID, value=覆盖的配置键值对
	NodeParamOverrides map[string]map[string]interface{} `json:"node_param_overrides,omitempty"`
	// NodeSwitchOverrides 每节点 switch_condition 覆盖，key=node 实例 instanceId，value=路由表达式
	NodeSwitchOverrides map[string]string `json:"node_switch_overrides,omitempty"`
	// NodeNameOverrides 每节点实例名称覆盖，key=node 实例 instanceId，value=节点显示名称
	NodeNameOverrides map[string]string `json:"node_name_overrides,omitempty"`
	// NodeCollapseOverrides 每节点实例参数配置区收起状态，key=node 实例 instanceId，value=true 表示收起
	NodeCollapseOverrides map[string]bool `json:"node_collapse_overrides,omitempty"`
	// ConfirmPublished 已确认修改被已发布根链引用的子链（保存后线上立即生效）
	ConfirmPublished bool `json:"confirm_published,omitempty"`
	// RootResponses 子链返回值定义（与根链同结构）：存在子链 DSL 的 additionalInfo.root_responses，
	// 子链里返回值节点按此写入返回值，引用该子链的节点把它作为本节点返回值，供下游引用。
	RootResponses []RootResponseItem `json:"root_responses,omitempty"`
}

// ============================================================
// Store 仓储接口
// ============================================================

// ProjectStore 项目仓储接口。
type ProjectStore interface {
	// Create 创建项目
	Create(ctx context.Context, def *ProjectDef) error
	// GetByID 按项目 ID 查询
	GetByID(ctx context.Context, project string) (*ProjectDef, error)
	// List 列出所有启用的项目
	List(ctx context.Context) ([]*ProjectDef, error)
	// Update 更新项目
	Update(ctx context.Context, def *ProjectDef) error
	// Delete 软删除项目
	Delete(ctx context.Context, project string) error
	// GetSecrets 按项目 ID 查询所有密钥明文（用于对外配置查询接口鉴权）
	GetSecrets(ctx context.Context, project string) ([]string, error)
}

// NodeStore 节点仓储接口。
type NodeStore interface {
	// Create 创建节点
	Create(ctx context.Context, def *NodeDef) error
	// BatchUpsert 批量 upsert 节点（按 project + node_id 冲突时更新全部字段）
	BatchUpsert(ctx context.Context, defs []*NodeDef) error
	// GetByID 按项目+节点 ID 查询
	GetByID(ctx context.Context, project, nodeID string) (*NodeDef, error)
	// ListByIDs 按项目+节点 ID 列表批量查询
	ListByIDs(ctx context.Context, project string, nodeIDs []string) ([]*NodeDef, error)
	// List 列出指定项目下的节点。onlyEnabled=true 时仅返回启用状态（用于编排组装），false 时返回全部（含禁用，用于管理列表）。
	List(ctx context.Context, project, namespace string, onlyEnabled bool) ([]*NodeDef, error)
	// Update 更新节点
	Update(ctx context.Context, def *NodeDef) error
	// Delete 软删除节点（按 project + nodeID）
	Delete(ctx context.Context, project, nodeID string) error
}

// SubChainStore 子规则链仓储接口。
type SubChainStore interface {
	// Create 创建子链
	Create(ctx context.Context, def *SubChainDef) error
	// BatchUpsert 批量 upsert 子链（按 project + chain_id 冲突时更新全部字段）
	BatchUpsert(ctx context.Context, defs []*SubChainDef) error
	// GetByID 按项目+子链 ID 查询
	GetByID(ctx context.Context, project, chainID string) (*SubChainDef, error)
	// ListByIDs 按项目+子链 ID 列表批量查询
	ListByIDs(ctx context.Context, project string, chainIDs []string) ([]*SubChainDef, error)
	// List 列出指定项目下的子链。onlyEnabled=true 时仅返回启用状态（用于编排组装），false 时返回全部（含禁用，用于管理列表）。
	List(ctx context.Context, project string, onlyEnabled bool) ([]*SubChainDef, error)
	// Update 更新子链
	Update(ctx context.Context, def *SubChainDef) error
	// Delete 软删除子链（按 project + chainID）
	Delete(ctx context.Context, project, chainID string) error
}

// RootChainStore 根规则链仓储接口。
type RootChainStore interface {
	// Create 创建根链
	Create(ctx context.Context, def *RootChainDef) error
	// GetByID 按项目+根链 ID 查询
	GetByID(ctx context.Context, chainID string) (*RootChainDef, error)
	// GetByKey 按项目+ChainKey 查询（project 与 chain_key 联合唯一）
	GetByKey(ctx context.Context, project, chainKey string) (*RootChainDef, error)
	// List 列出指定项目下所有启用的根链
	List(ctx context.Context, project string) ([]*RootChainDef, error)
	// Update 更新根链
	Update(ctx context.Context, def *RootChainDef) error
	// Delete 物理删除根链及其已逻辑删除的发布记录（按 project + chainID）
	Delete(ctx context.Context, project, chainID string) error
}

// RootChainReleaseStore 根链发布版本仓储接口。
type RootChainReleaseStore interface {
	// Create 创建发布版本
	Create(ctx context.Context, def *RootChainReleaseDef) error
	// ListByChain 列出指定根链的所有发布版本（按版本号倒序）
	ListByChain(ctx context.Context, project, chainID string) ([]*RootChainReleaseDef, error)
	// GetByVersion 查询指定发布版本
	GetByVersion(ctx context.Context, project, chainID, version string) (*RootChainReleaseDef, error)
	// GetCurrent 查询生产环境当前使用的发布版本
	GetCurrent(ctx context.Context, project, chainID string) (*RootChainReleaseDef, error)
	// ListCurrentByProject 列出指定项目下所有根链的当前发布版本
	ListCurrentByProject(ctx context.Context, project string) ([]*RootChainReleaseDef, error)
	// UsedVersions 列出指定根链用过的全部版本号（含已删除的版本）
	UsedVersions(ctx context.Context, project, chainID string) ([]string, error)
	// SetCurrent 将指定版本设为当前生产版本（同链其他版本置为非当前）
	SetCurrent(ctx context.Context, project, chainID, version string) error
}

// ActivityDef activity 模板定义。
// 存储可复用的 activity 配置模板，按 project 隔离。
// 配置使用 github.com/magic-lib/go-plat-utils/plugins/activity 中的 Activity 结构体字段，
// 在 Node 编辑器中 type=activity 时可通过下拉选择 activity 一键填充配置。
type ActivityDef struct {
	// Project 所属项目，用于多项目隔离
	Project string `json:"project"`
	// ActivityID activity 唯一标识（同一 project 内唯一），格式 A+6 位数字，如 A000001
	ActivityID string `json:"activity_id"`
	// Name 展示名称，方便在 UI 中识别和选择
	Name string `json:"name"`
	// ActNamespace 活动命名空间，对应 action.RegisterActor 的 Namespace
	ActNamespace string `json:"act_namespace"`
	// ActName 活动名称，对应 action.RegisterActor 的 Action 名称
	ActName string `json:"act_name"`
	// ActivityType 活动类型（可选），优先级高于通过 namespace+name 推导的类型
	ActivityType string `json:"activity_type,omitempty"`
	// Kind activity 大类型，决定测试时执行的访问方式。取值见 ActivityKind* 常量。
	// 当前默认 ActivityKindRedis（依赖 Redis 的 MQ 远程监听方式）；ActivityKindHTTP 走 HTTP 直连。
	Kind string `json:"kind,omitempty"`
	// HTTPConfig 当 Kind=ActivityKindHTTP 时生效，描述 HTTP 调用所需的配置（method/url/headers/body 模板）。
	HTTPConfig string `json:"http_config,omitempty"`
	// Arguments 默认参数绑定配置，JSON 格式（[]*param.BindConfig 数组）
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// ParamOptions 各参数的可选值（参数 key -> 可选值），引用公共可选值的已换成实际列表；列表接口实时计算，不入库
	ParamOptions map[string][]string `json:"param_options,omitempty"`
	// ArgTemplate 参数模板字符串，支持 {{id.responses.field}} 语法
	ArgTemplate string `json:"arg_template,omitempty"`
	// Responses 自定义返回值映射，JSON 格式
	Responses json.RawMessage `json:"responses,omitempty"`
	// ReturnValues 返回值设置列表（每一项从活动返回值 map 中提取指定 key 重命名输出）。
	// 若某一项 Key 为空，表示该返回值项返回活动返回的所有内容。
	ReturnValues json.RawMessage `json:"return_values,omitempty"`
	// AllowNilReturn 是否允许活动返回 nil。默认 false：定义了返回值却返回 nil 时按错误处理并告警；
	// 为 true 时不报错，new 一个空对象（或按返回值类型的零值）继续往下走。
	AllowNilReturn bool `json:"allow_nil_return,omitempty"`
	// Status 状态：1=启用，0=禁用
	Status int8 `json:"status"`
	// Description 描述
	Description string `json:"description,omitempty"`
	// Tags 标签列表，用于列表筛选与分组
	Tags []string `json:"tags,omitempty"`
	// TestStatus 测试状态汇总：success(至少一条成功) / failed(有记录但都失败) / none(无记录)
	TestStatus string `json:"test_status,omitempty"`
	// Heartbeat 心跳存活信息（管理端收集器实时计算，不入库）
	Heartbeat *ActivityHeartbeatInfo `json:"heartbeat,omitempty"`
	// PublishedInRootChain activity 是否已被发布到根链（含子链传递引用），为 true 时禁止编辑/删除。
	// 由列表接口按发布快照实时计算填充，不入库。
	PublishedInRootChain bool `json:"published_in_root_chain,omitempty"`
	// PublishedRootChains 引用了该 activity 且已发布（当前生效版本）的根链明细列表，含 ID、名称与版本号。
	// 由列表接口按发布快照实时计算填充，不入库；
	// 前端据此在 Activities 列表展示「已发布引用」数量，并在悬停时列出全部根链，便于人工处理。
	PublishedRootChains []*PublishedRootChainRef `json:"published_root_chains,omitempty"`
	// RefNodes 引用了该 activity 的全部 Node 明细（含节点 ID、名称及该节点是否已发布）。
	// 与 PublishedRootChains 是不同维度：后者是「最终的根链」，这里是「直接使用的节点」，
	// 用于修改 activity 前评估影响面。由列表接口实时计算填充，不入库。
	RefNodes []*RefNodeInfo `json:"ref_nodes,omitempty"`
	// RootChainRefs 引用了该 activity（含子链传递引用）的全部根链，标明已发布还是仅草稿引用。
	// 由列表接口实时计算填充，不入库；用于 Activities 列表「Root 引用」列展示。
	RootChainRefs []*RootChainUsageRef `json:"root_chain_refs,omitempty"`
	// CreatedAt 创建时间
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 更新时间
	UpdatedAt time.Time `json:"updated_at"`
}

// ActivityReturnValue 返回值设置项。
// 用于从活动返回值（map）中提取指定 key 重命名为返回值名称输出。
//   - Name 返回值名称（必填），作为下游引用时的标识。
//   - Key 从返回值 map 中取值的 key。为空表示返回活动返回的所有内容；
//     非空表示从返回值 map 中取对应 key 的值。
//     可选值来源于测试成功记录的返回结果 map 中所有的 key。
type ActivityReturnValue struct {
	// Name 返回值名称（必填）
	Name string `json:"name"`
	// Key 取值 key；空表示返回全部内容
	Key string `json:"key,omitempty"`
	// Type 返回值类型，用于输出时做格式转换。常用取值：string/number/boolean/array/object/json。
	// 空表示不做转换（保持原值）。
	Type string `json:"type,omitempty"`
}

type ActivityLogValue struct {
	RootChainID string         `json:"root_chain_id"`
	TraceID     string         `json:"trace_id"`
	SpanID      string         `json:"span_id"`
	Attributes  map[string]any `json:"attributes"`
}

// ActivityStore activity 模板仓储接口。
type ActivityStore interface {
	// Create 创建 activity
	Create(ctx context.Context, def *ActivityDef) error
	// GetByID 按项目+activity ID 查询
	GetByID(ctx context.Context, project, activityID string) (*ActivityDef, error)
	// GetByNamespaceName 按项目 + act_namespace + act_name 查询 activity 模板（唯一键定位）。
	// 节点编排里的 activity.Activity.Id 不能稳定对应 ActivityDef.ID，故使用 namespace+name 反查。
	GetByNamespaceName(ctx context.Context, project, actNamespace, actName string) (*ActivityDef, error)
	// List 列出指定项目下所有启用的 activity
	List(ctx context.Context, project string) ([]*ActivityDef, error)
	// Update 更新 activity
	Update(ctx context.Context, def *ActivityDef) error
	// Delete 软删除 activity（按 project + activityID）
	Delete(ctx context.Context, project, activityID string) error
	// NextActivityID 生成下一个 activity 自动 ID（如 A000001）
	NextActivityID(ctx context.Context) (string, error)
}

// ============================================================
// Node 内多 Activity 编排（方案 A：仅在单个 activity 类型节点内部执行）
// ============================================================

// Activity 执行模式：并行 / 串行。
// 用于 activity 类型节点内部编排多个 activity 时，声明每个 activity 相对前一个节点的执行方式。
const (
	// ActivityModeParallel 并行：与前一个已完成的节点（或上游）同时发起执行。
	// 首个元素前的并行元素会与首个元素一起并发执行。
	ActivityModeParallel = "parallel"
	// ActivityModeSerial 串行：等前一个元素执行完成后再顺序执行。
	ActivityModeSerial = "serial"
)

// ActivityItemDef 单个 activity 编排项，对应 activity 类型节点内部编排列表（二维 stages）中的一项。
// 与 ActivityDef 的区别：这里只描述「在哪个 namespace 下执行哪个 activity」以及参数绑定，
// 参数/返回值映射等复用所选 activity 模板（ActNamespace+ActName 唯一确定一个 activity 模板）。
//
// 二维编排模型（与 commnode.ActivityNode 的 stages 一致）：
//   - 外层数组（stages）按序「串行」执行；
//   - 内层数组（同一 stage）内的多个 activity「并行」执行；
//   - 后续 stage / 后续 activity 的参数可引用前面 activity 的返回值（{{id.responses}}），
//     或引用节点参数定义（{{node_param_key}}）。
type ActivityItemDef struct {
	// ActNamespace 活动命名空间（对应 action.RegisterActor 的 Namespace）。
	ActNamespace string `json:"act_namespace"`
	// ActName 活动名称（对应 action.RegisterActor 的 Action 名称）。
	ActName string `json:"act_name"`
	// Mode 已废弃：并行/串行改由二维 stages 结构表达（外层串行、内层并行），前端不再使用此字段。
	// Deprecated: 使用 NodeActivityConfig.Stages 二维数组替代。
	Mode string `json:"mode,omitempty"`
	// Name 展示名称（可选，方便 UI 识别，不入库逻辑使用）。
	Name string `json:"name,omitempty"`
	// Args 参数绑定：key 为 activity 的参数名（对应 arguments 中的 key），value 描述该参数的值来源。
	// 可选；为空时 worker 使用 activity 模板中的默认参数值。
	Args map[string]ActivityArgBind `json:"args,omitempty"`
}

// ActivityArgBind 单个 activity 参数的取值绑定。
//   - Source="value"：使用 Value 作为固定值（可填空字符串表示用 activity 模板默认值）。
//   - Source="ref_act"：引用本节点中「排在当前 activity 之前」的某个 activity 的输出（返回值或参数值），
//     Ref 为引用路径，形如 {{id.responses}} / {{id.responses.field}} / {{id.arguments.key}}（id 为前序 activity 实例 id）。
//   - Source="ref_node"：引用本节点参数定义中的某个 key，Ref 形如 {{node_param_key}}。
type ActivityArgBind struct {
	// Source 值来源："value"（固定值，默认）、"ref_act"（引用前序 activity）、"ref_node"（引用本节点参数）。
	Source string `json:"source,omitempty"`
	// Value 固定值来源时填写。
	Value string `json:"value,omitempty"`
	// Ref 引用来源时的引用路径（见 ActivityArgBind 注释中的语法）。
	Ref string `json:"ref,omitempty"`
}

// ActivityArgSourceValue 固定值来源标识。
const ActivityArgSourceValue = "value"

// ActivityArgSourceRefAct 引用前序 activity 输出（返回值/参数值）来源标识。
const ActivityArgSourceRefAct = "ref_act"

// ActivityArgSourceRefNode 引用本节点参数定义来源标识。
const ActivityArgSourceRefNode = "ref_node"

// ActivityRefPathPrefix 引用路径语法：以 "{{" 开头、以 "}}" 结尾，中间为引用表达式。
// 引用表达式语法（与 commnode.ActivityNode 内部执行模型一致）：
//   - {{id}}                前序 activity 实例 id 的返回值整体（等价 {{id.responses}}）
//   - {{id.responses}}      前序 activity 返回值整体
//   - {{id.responses.field}} 前序 activity 返回值内的某个字段
//   - {{id.arguments.key}}  前序 activity 被传入的参数值内的某个字段
//   - {{node_param_key}}   本节点参数定义中的某个 key（运行时作为消息 data 的顶层 key）
//
// 内部执行结构（公共约定 / 运行时数据模型）：
// 每个 activity 执行后，其运行时上下文以「实例 id」为键暴露在共享变量空间 paramx.ParamCtx 中，
// 结构等价于：
//
//	map[instanceId]struct{
//	    responses map[string]any // 该 activity 的返回值（整体可用 {{id.responses}}，单字段用 {{id.responses.field}}）
//	    arguments map[string]any // 调用该 activity 时传入的参数值（单字段用 {{id.arguments.key}}）
//	}

// NodeActivityConfig activity 类型节点的内部编排配置。
// 约定存放在 NodeDef.Configuration.node_config.stages（二维数组）中。
//   - 外层数组：串行执行的「阶段（stage）」；
//   - 内层数组：同一阶段内「并行」执行的 activity 列表。
//
// 兼容旧结构：
//   - 旧扁平数组 configuration.activities（含 mode）在读取时由前端转换为 stages；
//   - 当 stages 为空且 node_config.act_namespace/act_name 存在时，worker 回退执行单个 activity。
//
// 引用语义（与 commnode.ActivityNode 一致，详见 ActivityRefPathPrefix 注释）：
//   - 后续 activity 参数可引用前面 activity 的返回值或参数值，路径形如 {{id.responses.field}} / {{id.arguments.key}}；
//   - 也可引用本节点参数定义，路径形如 {{node_param_key}}。
//   - 重要约束：同一 stage 内的 activity 是「并行同时」执行的，彼此不可保证先后，故**不能互相引用**；
//     只有「串行排在前面」的 stage 中的 activity 才可被引用（前端 prevActivitiesBefore 已按此约束过滤）。
type NodeActivityConfig struct {
	// Stages 二维编排：外层串行（阶段），内层并行（同阶段 activity）。
	// 每个元素结构同 ActivityItemDef（含 act_namespace/act_name/id/arguments）。
	Stages [][]ActivityItemDef `json:"stages"`
}

// ============================================================
// Activity 测试记录
// ============================================================

// ActivityTestRecordDef activity 测试记录定义。
// 每次"测试单个 activity"时，保存本次测试传入的参数、环境变量以及返回结果，方便后期查看。
type ActivityTestRecordDef struct {
	// Project 所属项目
	Project string `json:"project"`
	// RecordID 测试记录唯一标识（如 T000001，同 project 内唯一）
	RecordID string `json:"record_id"`
	// ActivityID 被测 activity ID
	ActivityID string `json:"activity_id"`
	// ActivityName 被测 activity 名称（快照，便于查看）
	ActivityName string `json:"activity_name"`
	// EnvName 测试使用的环境名（决定 Redis 等依赖配置）
	EnvName string `json:"env_name,omitempty"`
	// InputParams 测试时传入的参数（JSON 字符串）
	InputParams string `json:"input_params"`
	// EnvVars 测试时使用的环境变量（JSON 字符串，可选，配合 env_name 使用）
	EnvVars string `json:"env_vars,omitempty"`
	// Status 测试结果：success / fail
	Status string `json:"status"`
	// Result activity 返回结果（JSON 字符串）
	Result string `json:"result,omitempty"`
	// ErrorMsg 失败时的错误信息
	ErrorMsg string `json:"error_msg,omitempty"`
	// CreatedAt 创建时间
	CreatedAt time.Time `json:"created_at"`
}

// ActivityTestRecordStore activity 测试记录仓储接口。
type ActivityTestRecordStore interface {
	// Create 创建测试记录
	Create(ctx context.Context, def *ActivityTestRecordDef) error
	// GetByID 按项目+记录 ID 查询
	GetByID(ctx context.Context, project, recordID string) (*ActivityTestRecordDef, error)
	// ListByActivity 列出指定 activity 下所有测试记录（按时间倒序）
	ListByActivity(ctx context.Context, project, activityID string) ([]*ActivityTestRecordDef, error)
	// Delete 删除测试记录（按 project + record_id）
	Delete(ctx context.Context, project, recordID string) error
	// NextRecordID 生成下一个测试记录自动 ID（如 T000001）
	NextRecordID(ctx context.Context, project string) (string, error)
	// ListTestStatusByActivities 批量查询每个 activity 的测试状态汇总（可按 env 限定环境）。
	// 返回值：activity_id -> "success"(至少一条成功) / "failed"(有记录但无成功) / "none"(无记录)。
	ListTestStatusByActivities(ctx context.Context, project string, env string, activityIDs []string) (map[string]string, error)
}

// ============================================================
// Activity 执行日志
// ============================================================

// ActivityHeartbeatInfo 心跳存活信息，用于前端进度条展示。
type ActivityHeartbeatInfo struct {
	// Ratio 最近 1 分钟心跳存活比例 [0,1]
	Ratio float64 `json:"ratio"`
	// Count 最近 1 分钟实际心跳次数
	Count int `json:"count"`
}

// PublishedActivityRef 标识一个「已被发布到根链（当前生效版本）」的 activity，
// 供管理端离线告警等场景筛选「线上正在跑」的 activity：
// 未加入发布（仅草稿 / 未被任何已发布根链引用）的 activity 不在其中，因此不会触发离线告警。
type PublishedActivityRef struct {
	// Project 项目名
	Project string `json:"project"`
	// ActNamespace 活动命名空间
	ActNamespace string `json:"act_namespace"`
	// ActName 活动名称
	ActName string `json:"act_name"`
}

// ActivityLogDef activity 执行日志定义。
// 由管理端收集器消费 worker 上报的日志后落库，前端可按 activity 查看与检索。
type ActivityLogDef struct {
	// ID 自增主键
	ID uint `json:"id"`
	// Project 所属项目
	Project string `json:"project"`
	// Env 环境名
	Env string `json:"env"`
	// ActNamespace 活动命名空间
	ActNamespace string `json:"act_namespace"`
	// ActName 活动名称
	ActName string `json:"act_name"`
	// EventID 消息/链路 ID
	EventID string `json:"event_id,omitempty"`
	// Level 日志级别：info / error
	Level string `json:"level"`
	// Timestamp 日志时间戳（unix 秒）
	Timestamp int64 `json:"timestamp"`
	// DurationMs 执行耗时（毫秒）
	DurationMs int64 `json:"duration_ms,omitempty"`
	// Payload 请求入参（任意 JSON，由 worker 上报，可能为对象）
	Payload json.RawMessage `json:"payload,omitempty"`
	// Result 执行结果（任意 JSON，由 worker 上报，可能为对象）
	Result json.RawMessage `json:"result,omitempty"`
	// ErrorMsg 错误信息（兼容 worker 上报的 "error" 字段名）
	ErrorMsg string `json:"error_msg,omitempty"`
	// Error 兼容 worker 上报的 "error" 字段名（采集时合并到 ErrorMsg）
	Error string `json:"error,omitempty"`
	// RootChainID 根链 ID，用于按根链聚合查询整个流程的日志
	RootChainID string `json:"root_chain_id,omitempty"`
	// TraceID 链路 ID（分布式追踪），用于串联一次完整执行的所有日志
	TraceID string `json:"trace_id,omitempty"`
	// SpanID 跨度 ID（分布式追踪），标识本次 activity 执行的跨度
	SpanID string `json:"span_id,omitempty"`
	// NodeSpanID 所属 node 的 span ID（由 ActivityNode 在执行时注入），
	// 用于关联 wf_node_logs（node 侧使用相同语义的 span_id），实现 node -> activity 的层级关联。
	NodeSpanID string `json:"node_span_id,omitempty"`
	// Attributes 动态附加属性（JSON 字符串），用于存储与本次执行相关的自定义键值对，
	// 例如业务维度标记、扩展上下文等，便于后续按属性检索或展示。
	Attributes string `json:"attributes,omitempty"`
	// CreatedAt 落库时间
	CreatedAt time.Time `json:"created_at"`
}

// ActivityLogFilter 日志检索过滤条件。
type ActivityLogFilter struct {
	// Level 级别精确匹配（info/error）
	Level string `json:"level,omitempty"`
	// ActNamespace 命名空间精确匹配
	ActNamespace string `json:"act_namespace,omitempty"`
	// ActName 活动名称精确匹配
	ActName string `json:"act_name,omitempty"`
	// EventID 链路 ID 精确匹配
	EventID string `json:"event_id,omitempty"`
	// Env 环境名精确匹配（如 dev/test/prod）
	Env string `json:"env,omitempty"`
	// RootChainID 根链 ID 精确匹配
	RootChainID string `json:"root_chain_id,omitempty"`
	// TraceID 链路 ID 精确匹配
	TraceID string `json:"trace_id,omitempty"`
	// SpanID 跨度 ID 精确匹配
	SpanID string `json:"span_id,omitempty"`
	// NodeSpanID 所属 node 的 span ID 精确匹配，用于按 node 关联查询其下所有 activity
	NodeSpanID string `json:"node_span_id,omitempty"`
	// Keyword 关键词模糊匹配 payload/result/error_msg
	Keyword string `json:"keyword,omitempty"`
	// Start 时间范围起点（unix 秒，包含）
	Start int64 `json:"start,omitempty"`
	// End 时间范围终点（unix 秒，包含）
	End int64 `json:"end,omitempty"`
	// Limit 返回条数上限（默认 50，最大 1000）
	Limit int `json:"limit,omitempty"`
	// Offset 分页偏移量（与 Limit 配合）
	Offset int `json:"offset,omitempty"`
}

// ActivityLogPage 日志分页查询结果，包含当前页数据与总条数。
type ActivityLogPage struct {
	List     []*ActivityLogDef `json:"list"`
	Total    int64             `json:"total"`
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
}

// ActivityLogStore activity 执行日志仓储接口。
type ActivityLogStore interface {
	// Create 创建一条执行日志
	Create(ctx context.Context, def *ActivityLogDef) error
	// ListByActivity 列出指定 activity 的执行日志，支持按字段过滤、关键词搜索与分页（按时间倒序）
	// actName 为活动唯一标识（act_name），用于限定当前 activity 范围
	ListByActivity(ctx context.Context, project, actName string, filter *ActivityLogFilter) ([]*ActivityLogDef, int64, error)
	// DeleteByActivity 删除指定 activity 的全部日志
	DeleteByActivity(ctx context.Context, project, actName string) error
}

// NodeLogDef node 运行日志：记录单个 node 执行时的入参与返回值，便于在前端查看每个 node 的运行情况。
// 由管理端 collector 从 redis（workflow:node:log:<namespace>）消费后落库 wf_node_logs。
type NodeLogDef struct {
	ID         uint   `json:"id"`
	Project    string `json:"project"`
	Env        string `json:"env"`
	NodeID     string `json:"node_id"`
	NodeName   string `json:"node_name"`
	EventID    string `json:"event_id"`
	Level      string `json:"level"`
	Timestamp  int64  `json:"timestamp"`
	DurationMs int64  `json:"duration_ms"`
	// Payload node 执行的全部入参（全局参数 + 本节点参数），JSON 字符串
	Payload json.RawMessage `json:"payload"`
	// Arguments node 执行的输入参数（取自 payload.arguments），JSON 字符串，便于按 node 直接查看入参
	Arguments json.RawMessage `json:"arguments"`
	// Result node 执行后的返回值（按本节点 responses 配置提取），JSON 字符串
	Result string `json:"result"`
	// ErrorMsg 执行错误信息（成功为空）
	ErrorMsg string `json:"error_msg"`
	// Error 兼容 worker/组件上报时使用的 "error" 字段名
	Error string `json:"error"`
	// TraceID 本次执行的分布式追踪 ID，用于回查本次执行产生的 activity 日志（wf_activity_logs.trace_id）
	TraceID     string `json:"trace_id"`
	RootChainID string `json:"root_chain_id"`
	// RootChainReleaseID 本次执行对应的根链发布版本标识（形如 R000005@3），用于追溯当时执行的是哪个发布版本。
	RootChainReleaseID string `json:"root_chain_release_id"`
	SpanID             string `json:"span_id"`
	// ChainID 节点实际所在的链：主链节点为根链 ID，子链（经调用子链节点执行）里的节点为子链 ID（如 F000001）。
	ChainID string `json:"chain_id"`
	// CallPath 子链调用路径：调用该子链的子链节点实例 ID，多层嵌套用 "/" 拼接（如 F000001__2p0mg/F000003__abcde）；主链节点为空。
	CallPath string `json:"call_path"`
	// ExecID 本次执行的唯一 ID（每次流程启动生成），同一次执行的节点日志共用，用于统计划分执行；旧数据为空。
	ExecID string `json:"exec_id"`
	// RelationType 该 node 执行完成后往下传递的连接类型（relationType），
	// 对应 rulego 的 TellSuccess/TellFailure/TellNext 等，取值如 Success/Failure/True/False 或自定义字符串。
	// 用于回查本次 node 走了哪条分支链路。
	RelationType string    `json:"relation_type"`
	CreatedAt    time.Time `json:"created_at"`
}

// NodeLogFilter node 运行日志查询过滤条件。
type NodeLogFilter struct {
	// Level 级别精确匹配（info/error）
	Level string `json:"level,omitempty"`
	// NodeID node 精确匹配
	NodeID string `json:"node_id,omitempty"`
	// NodeName node 名称模糊匹配
	NodeName string `json:"node_name,omitempty"`
	// Env 环境名精确匹配
	Env string `json:"env,omitempty"`
	// TraceID 链路 ID 精确匹配（用于跨 node/activity 回查）
	TraceID string `json:"trace_id,omitempty"`
	// RootChainID 根链 ID 精确匹配（用于按根链过滤 node 运行日志）
	RootChainID string `json:"root_chain_id,omitempty"`
	// ChainID 节点所在链 ID 精确匹配（用于只看某条子链里节点的运行日志）
	ChainID string `json:"chain_id,omitempty"`
	// Keyword 关键词模糊匹配 payload/result/error_msg
	Keyword string `json:"keyword,omitempty"`
	// Start 时间范围起点（unix 秒，包含）
	Start int64 `json:"start,omitempty"`
	// Limit 每页条数
	Limit int `json:"limit,omitempty"`
	// Offset 偏移量
	Offset int `json:"offset,omitempty"`
}

// NodeLogDayStat node 日志按天聚合统计：某 node 在某天的总访问量与错误量。
type NodeLogDayStat struct {
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	// Date 统计日期，格式 2006-01-02
	Date string `json:"date"`
	// Total 当天该 node 的总执行次数（访问量）
	Total int64 `json:"total"`
	// Errors 当天该 node 的错误执行次数
	Errors int64 `json:"errors"`
}

// StatsExecWindow 统计口径：同一 trace_id + 同一根链、落在同一个 10 分钟窗口内的 node 日志算一次执行。
// trace_id 由业务单号派生，同一笔业务隔几天再次触发也会复用同一个 trace_id，所以不能只按 trace_id 去重。
const StatsExecWindow = 600

// StatsExecBucketRow 执行耗时分布的聚合行：某根链某发布版本下，耗时落在同一对数分桶内的执行汇总。
type StatsExecBucketRow struct {
	RootChainID string `json:"root_chain_id"`
	// ReleaseID 执行时的发布版本标识（形如 R000005@3），草稿执行为空
	ReleaseID string `json:"release_id"`
	// Bucket 耗时分桶：FLOOR(LN(耗时ms+1)*10)，相邻桶约差 10%
	Bucket int `json:"bucket"`
	// Count 执行次数；Failed 其中有节点报错的次数
	Count  int64 `json:"count"`
	Failed int64 `json:"failed"`
	// SumMs 耗时总和（毫秒），耗时为最早节点开始到最晚节点结束（日志时间戳为秒级，属近似值）
	SumMs int64 `json:"sum_ms"`
	// LastMs 最近一次执行结束时间（毫秒时间戳）
	LastMs int64 `json:"last_ms"`
}

// StatsErrorRow node 错误日志按（节点模板、节点名、错误信息）聚合的原始行。
type StatsErrorRow struct {
	// NodeID 节点模板 ID（已去掉实例后缀）
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	ErrorMsg string `json:"error_msg"`
	Count    int64  `json:"count"`
	// LastTs 最近一次出现时间（秒级时间戳）
	LastTs int64 `json:"last_ts"`
	// TraceID 其中一次出现的 trace_id，用于跳转日志页查看样例
	TraceID string `json:"trace_id"`
}

// StatsOverview 统计页概览：汇总卡片、根链统计、错误排行。
type StatsOverview struct {
	Env        string           `json:"env"`
	Days       int              `json:"days"`
	Summary    *StatsSummary    `json:"summary"`
	RootChains []*RootChainStat `json:"root_chains"`
	Errors     []*ErrorStat     `json:"errors"`
}

// StatsSummary 统计页汇总卡片。
type StatsSummary struct {
	// Executions 根链执行次数（口径见 StatsExecWindow，只统计现存根链）
	Executions int64 `json:"executions"`
	// FailedExecutions 有节点报错的执行次数
	FailedExecutions int64 `json:"failed_executions"`
	// SuccessRate 成功率 [0,1]，无执行时为 0
	SuccessRate float64 `json:"success_rate"`
	// NodeTotal / NodeErrors node 执行总次数与报错次数（含节点单测等非根链执行）
	NodeTotal  int64 `json:"node_total"`
	NodeErrors int64 `json:"node_errors"`
	// AvgMs / P95Ms 根链执行端到端耗时，P95 取耗时分桶上界（误差约 10%）
	AvgMs int64 `json:"avg_ms"`
	P95Ms int64 `json:"p95_ms"`
	// ActivityPublished / ActivityOnline 已发布 activity 数与其中有心跳的数量；未选环境时为 nil
	ActivityPublished *int `json:"activity_published,omitempty"`
	ActivityOnline    *int `json:"activity_online,omitempty"`
}

// RootChainStat 单条根链的执行统计。
type RootChainStat struct {
	ChainID string `json:"chain_id"`
	Name    string `json:"name"`
	ExecStat
	// Versions 按发布版本拆分（版本号倒序，草稿执行排最后）
	Versions []*RootChainVersionStat `json:"versions"`
}

// RootChainVersionStat 根链某个发布版本（或草稿）的执行统计。
type RootChainVersionStat struct {
	ReleaseID string `json:"release_id"`
	// Version 发布版本号，0 表示草稿执行
	Version string `json:"version"`
	ExecStat
}

// ExecStat 一组执行的通用统计指标。
type ExecStat struct {
	Executions int64   `json:"executions"`
	Failed     int64   `json:"failed"`
	FailRate   float64 `json:"fail_rate"`
	AvgMs      int64   `json:"avg_ms"`
	P95Ms      int64   `json:"p95_ms"`
	// LastAt 最近一次执行结束时间（毫秒时间戳）
	LastAt int64 `json:"last_at"`
}

// ErrorStat 错误排行项：同一节点模板下归一化后相同的错误信息合并计数。
type ErrorStat struct {
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	Message  string `json:"message"`
	Count    int64  `json:"count"`
	// LastAt 最近一次出现时间（毫秒时间戳）
	LastAt int64 `json:"last_at"`
	// TraceID 最近一组错误中的样例 trace_id，用于跳转日志页
	TraceID string `json:"trace_id"`
}

// NodeLogStore node 运行日志仓储接口。
type NodeLogStore interface {
	// Create 创建一条 node 运行日志
	Create(ctx context.Context, def *NodeLogDef) error
	// ListByNode 列出指定 node 的运行日志，按时间倒序，支持分页
	ListByNode(ctx context.Context, project, nodeID string, limit, offset int) ([]*NodeLogDef, int64, error)
	// ListByFilter 按条件全局查询 node 运行日志（按时间倒序），支持分页
	ListByFilter(ctx context.Context, project string, f *NodeLogFilter) ([]*NodeLogDef, int64, error)
}

// ============================================================
// DSLBuilder 接口
// ============================================================

// DSLBuilder 规则链 DSL 组装器接口。
type DSLBuilder interface {
	// Build 根据 BuildRequest 组装生成 RootChainDSL JSON
	Build(ctx context.Context, req *BuildRequest) (*RootChainDef, error)
}

// ============================================================
// JSON 值类型（用于 GORM 序列化 Configuration/AdditionalInfo）
// ============================================================

// JSONMap JSON map 类型，实现 sql.Scanner 和 driver.Valuer 接口。
type JSONMap map[string]interface{}

// Scan 实现 sql.Scanner 接口。
func (j *JSONMap) Scan(value interface{}) error {
	if value == nil {
		*j = nil
		return nil
	}
	bytes, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("failed to scan JSONMap: expected []byte, got %T", value)
	}
	return json.Unmarshal(bytes, j)
}

// Value 实现 driver.Valuer 接口。
func (j JSONMap) Value() (driver.Value, error) {
	if j == nil {
		return nil, nil
	}
	return json.Marshal(j)
}
