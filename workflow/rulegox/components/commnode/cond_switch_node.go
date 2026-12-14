package commnode

import (
	"fmt"
	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-utils/templates"
	"github.com/magic-lib/go-plat-utils/utils/httputil/param"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/redis/go-redis/v9"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
	"github.com/rulego/rulego/components/base"
	"time"
)

type condSwitchCfg struct {
	SwitchCondition string `json:"switch_condition"`
}

// condSwitchInputCfg 编排时在本链为条件判断节点定义的参数（组装 DSL 时写入 configuration.input_params）。
type condSwitchInputCfg struct {
	InputParams []*ParamInputParam `json:"input_params"`
}

type CondSwitchNode struct {
	Configuration   *CommConfiguration `json:"configuration"`
	switchCondition string
	// inputParams 本链定义的参数，来源取不到值时按其默认值解析
	inputParams []*ParamInputParam
	nodeLogCli  *redis.Client
	ruleObj     *templates.RuleExprEngine
	// nodeName node 中文名（来自 DSL 中 ruleNode.Name，由管理端 builder 写入 NodeDef.Name），
	// 在 Init 时从 SelfDefinition 解析并缓存，用于上报 node 运行日志的 node_name 字段。
	nodeName string
}

// Type 返回组件类型
// Type returns the component type identifier.
func (x *CondSwitchNode) Type() string {
	return common.CondSwitchNodeTypeName
}

// New 创建新实例
// New creates a new instance.
func (x *CondSwitchNode) New() types.Node {
	return &CondSwitchNode{}
}

// Init 初始化组件，验证并编译表达式
// Init initializes the component.
func (x *CondSwitchNode) Init(_ types.Config, configuration types.Configuration) error {
	commonConfig := new(CommConfiguration)
	err := conv.Unmarshal(configuration, commonConfig)
	if err != nil {
		return fmt.Errorf("condRouter error parsing configuration: %s, %v", conv.String(configuration), err)
	}
	x.Configuration = commonConfig
	// 缓存 node 中文名（DSL 中 ruleNode.Name 由管理端 builder 写入 NodeDef.Name），
	// 供上报 node 运行日志时填充 node_name 字段。
	ruleNode := base.NodeUtils.GetSelfDefinition(configuration.Copy())
	if ruleNode.Name != "" {
		x.nodeName = ruleNode.Name
	}
	// condition 在 Init 里一次解析好：节点实例会被并发消息共享，放到 OnMsg 里惰性写字段有数据竞争；
	// 解析失败在这里返回 error（加载链时即报错），而不是在 OnMsg 里 panic 让这条分支静默消失。
	newCond := new(condSwitchCfg)
	if err := conv.Unmarshal(x.Configuration.NodeConfig, newCond); err != nil {
		return fmt.Errorf("condRouter error parsing node_config: %s, %v", conv.String(x.Configuration.NodeConfig), err)
	}
	x.switchCondition = newCond.SwitchCondition
	inputCfg := new(condSwitchInputCfg)
	if err := conv.Unmarshal(configuration, inputCfg); err != nil {
		return fmt.Errorf("condRouter error parsing input_params: %w", err)
	}
	x.inputParams = inputCfg.InputParams
	x.ruleObj = templates.NewRuleExprEngine()
	return nil
}

// OnMsg 处理消息，通过评估编译的表达式来过滤消息
// OnMsg processes incoming messages by evaluating the compiled expression.
func (x *CondSwitchNode) OnMsg(ctx types.RuleContext, msg types.RuleMsg) {
	allParamStr := msg.GetData()
	allParams := new(paramx.FlowContext)
	if err := conv.Unmarshal(allParamStr, allParams); err != nil {
		ctx.TellFailure(msg, err)
		return
	}

	startTime := time.Now().UnixMilli()

	actMetaData := getActionMeta(msg)

	currNodeId := getNodeId(ctx)
	nodeStr := string(currNodeId)

	nodeSpanId := newNodeSpanID()

	nodeParams, argErr := NodeArguments(allParams, currNodeId, x.Configuration.ArgTemplate, x.Configuration.Arguments)
	if argErr == nil {
		nodeParams = x.applyInputDefaults(allParams, nodeParams)
	}

	// 参数解析失败：与 Activity 节点一致，走 Failure 分支
	if argErr != nil {
		nodeCli, cliErr := pushNodeLog(x.nodeLogCli, actMetaData, nodeSpanId, 0, nodeStr, x.nodeName, "fail", "error", types.Failure, allParams, nil, nil, argErr)
		if cliErr == nil && x.nodeLogCli == nil {
			x.nodeLogCli = nodeCli
		}
		ctx.TellFailure(msg, argErr)
		return
	}
	allParams.SetStepArguments(currNodeId, nodeParams)
	// 返回值在路由判断之前算好，路由条件里可以用 [responses.<返回值键>] 引用
	nodeResp := x.applyNodeResponses(allParams, currNodeId)

	condStr := x.switchCondition
	if condStr == "" {
		// 未配置路由条件：与 Activity 节点一致，默认走 Success 分支
		msg.SetData(conv.String(allParams))
		nodeCli, cliErr := pushNodeLog(x.nodeLogCli, actMetaData, nodeSpanId, 0, nodeStr, x.nodeName, "success", "info", types.Success, allParams, nodeParams, nodeResp, nil)
		if cliErr == nil && x.nodeLogCli == nil {
			x.nodeLogCli = nodeCli
		}
		ctx.TellSuccess(msg)
		return
	}
	stepDataMap, _ := allParams.StepMaps(currNodeId)

	relationType, conResult, err := routeByCondition(x.ruleObj, condStr, stepDataMap)
	if err != nil {
		nodeCli, cliErr := pushNodeLog(x.nodeLogCli, actMetaData, nodeSpanId, 0, nodeStr, x.nodeName, "fail", "error", types.Failure, allParams, nil, nil, err)
		if cliErr == nil && x.nodeLogCli == nil {
			x.nodeLogCli = nodeCli
		}
		ctx.TellFailure(msg, err)
		return
	}

	durationMs := time.Now().UnixMilli() - startTime

	nodeCli, cliErr := pushNodeLog(x.nodeLogCli, actMetaData, nodeSpanId, durationMs, nodeStr, x.nodeName, "success", "info", relationType, allParams, nodeParams, condSwitchLogResult(nodeResp, conResult), nil)
	if cliErr == nil && x.nodeLogCli == nil {
		x.nodeLogCli = nodeCli
	}

	msg.SetData(conv.String(allParams))

	ctx.TellNext(msg, relationType)
}

// condSwitchLogResult 节点日志 result 记录的内容：配置了返回值时记录返回值（条件判断结果已体现在分支 True/False 上），
// 未配置返回值时记录条件判断结果。
func condSwitchLogResult(nodeResp map[string]any, conResult any) any {
	if len(nodeResp) > 0 {
		return nodeResp
	}
	return conResult
}

// applyNodeResponses 按节点的返回值定义（Configuration.responses）求值并写入本节点的返回值：
// 求值上下文是本节点的 step 数据（arguments 为本节点参数），formula 类型按公式计算，与 Activity 节点一致。
// 未配置返回值定义时不写入，返回 nil。
func (x *CondSwitchNode) applyNodeResponses(allParams *paramx.FlowContext, currNodeId paramx.StepId) map[string]any {
	if x.Configuration == nil || len(x.Configuration.Responses) == 0 {
		return nil
	}
	stepDataMap, _ := allParams.StepMaps(currNodeId)
	resp := replaceBindConfig(x.ruleObj, stepDataMap, x.Configuration.Responses)
	allParams.SetStepResponse(currNodeId, resp)
	return resp
}

// applyInputDefaults 处理本链定义的参数，与参数输入节点的语义一致：
// 来源取到值时按转换类型转换（formula 除外）；取不到值（未配置或为空）时按默认值解析，没有默认值则保持原样。
func (x *CondSwitchNode) applyInputDefaults(allParams *paramx.FlowContext, nodeParams map[string]any) map[string]any {
	if len(x.inputParams) == 0 {
		return nodeParams
	}
	if nodeParams == nil {
		nodeParams = make(map[string]any, len(x.inputParams))
	}
	exprs := make(map[string]string, len(x.Configuration.Arguments))
	for _, b := range x.Configuration.Arguments {
		if b != nil {
			exprs[b.Key] = conv.String(b.Value)
		}
	}
	var allDataMap map[string]any
	for _, p := range x.inputParams {
		if p == nil || p.Key == "" {
			continue
		}
		if v, ok := nodeParams[p.Key]; ok && !isEmptyParamValue(v, exprs[p.Key]) {
			if p.Type != "" && p.Type != "formula" {
				if cv, ok := conv.ConvertForTypeString(p.Type, v); ok {
					nodeParams[p.Key] = cv
				}
			}
			continue
		}
		if p.Value == "" {
			continue
		}
		if allDataMap == nil {
			allDataMap, _ = allParams.ToMaps()
		}
		def := replaceBindConfig(x.ruleObj, allDataMap, []*param.BindConfig{{Key: p.Key, Value: p.Value, Type: p.Type}})
		nodeParams[p.Key] = def[p.Key]
	}
	return nodeParams
}

// Desc returns the component description
func (x *CondSwitchNode) Desc() string {
	return "Routes to True/False. Variables: id, ts, data, msg, metadata, type, dataType"
}

// Destroy 清理资源
// Destroy cleans up resources.
func (x *CondSwitchNode) Destroy() {
}

// init 注册ExprFilterNode组件
// init registers the ExprFilterNode component with the default registry.
func init() {
	Registry.Add(&CondSwitchNode{})
	_ = rulego.Registry.Register(&CondSwitchNode{})
}
