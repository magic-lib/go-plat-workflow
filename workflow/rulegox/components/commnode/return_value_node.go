package commnode

import (
	"log"
	"strings"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-utils/templates"
	"github.com/magic-lib/go-plat-utils/utils/httputil/param"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
	"github.com/redis/go-redis/v9"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
	"github.com/rulego/rulego/components/base"
)

// ReturnValueNode 根链返回值节点（custom/ReturnValue）。
//
// 作用：在根链编排时，把"返回值定义"里配置的 Key 列表作为该节点的参数面板展示；
// 用户在各分支上为每个 Key 填写取值表达式（沿用现有节点参数的占位符写法，如
// {{steps.<实例ID>.responses.x}} / {{arguments.x}} / 字面量）。流程执行到该节点时，
// 把解析后的值写入整条根链的 FlowContext.Responses，再随 msg.Data 向下/向结束节点传递。
//
// 多分支场景天然由"只触达执行分支"实现差异化返回：仅被执行的那个分支会走到该节点并写入；
// 若同时只存在一个 Return 节点（无分支），则直接写返回值；若有多个分支各放一个 Return 节点，
// 真正执行到的那个会写入（后写的覆盖前写的，符合"实际执行的分支胜出"语义）。
//
// 该节点不再依赖 DSL 中 additionalInfo.root_responses 的静态 Value 解析（已由本节点运行期写入取代）。
type ReturnValueNode struct {
	Configuration *CommConfiguration
	ruleObj       *templates.RuleExprEngine
	nodeLogCli    *redis.Client
	nodeName      string
}

func (x *ReturnValueNode) Type() string {
	return common.ReturnValueNodeTypeName
}

// Destroy 清理资源（无状态，无需处理）。
func (x *ReturnValueNode) Destroy() {
}

func (x *ReturnValueNode) New() types.Node {
	cfg := new(CommConfiguration)
	if x.Configuration != nil {
		_ = conv.Unmarshal(x.Configuration, cfg)
	}
	node := &ReturnValueNode{
		Configuration: cfg,
		ruleObj:       x.ruleObj,
	}
	if node.ruleObj == nil {
		node.ruleObj = templates.NewRuleExprEngine()
	}
	return node
}

func (x *ReturnValueNode) Init(_ types.Config, configuration types.Configuration) error {
	x.Configuration = new(CommConfiguration)
	if len(configuration) == 0 {
		return nil
	}
	ruleNode := base.NodeUtils.GetSelfDefinition(configuration.Copy())
	if err := conv.Unmarshal(ruleNode.Configuration, x.Configuration); err != nil {
		return err
	}
	x.ruleObj = templates.NewRuleExprEngine()
	if ruleNode.Name != "" {
		x.nodeName = ruleNode.Name
	}
	return nil
}

// OnMsg 反序列化运行上下文，按本节点 arguments（返回值 Key->取值表达式）解析每个 Key，
// 再把所在链返回值定义里本节点未配置的 Key 按类型零值补齐，
// 写入 FlowContext.Responses 后重新序列化并 TellSuccess。
func (x *ReturnValueNode) OnMsg(ctx types.RuleContext, msg types.RuleMsg) {
	metaDataAny := msg.GetMetadata()
	metaDataMap := make(map[string]any)
	metaDataAny.ForEach(func(key string, value string) bool {
		metaDataMap[key] = value
		return true
	})
	actMetaData := new(rulegox.ActivityMetaData)
	_ = conv.Unmarshal(metaDataMap, actMetaData)

	currNodeId := getNodeId(ctx)
	nodeStr := string(currNodeId)

	nodeSpanId := newNodeSpanID()

	allParam := new(paramx.FlowContext)
	if err := conv.Unmarshal(msg.GetData(), allParam); err != nil {
		// 无法解析则原样向下传递，不中断链路

		nodeCli, cliErr := pushNodeLog(x.nodeLogCli, actMetaData, nodeSpanId, 0, nodeStr, x.nodeName, "fail", "error", types.Failure, allParam,
			returnValueLogArgs(), allParam.Responses, err)
		if cliErr == nil && x.nodeLogCli == nil {
			x.nodeLogCli = nodeCli
		}

		ctx.TellSuccess(msg)
		return
	}
	defs := chainResponseDefs(ctx)
	if len(x.Configuration.Arguments) == 0 && len(defs) == 0 {
		ctx.TellSuccess(msg)
		return
	}
	var resolved map[string]any
	if len(x.Configuration.Arguments) > 0 {
		allDataMap, _ := allParam.ToMaps()
		resolved = replaceBindConfig(x.ruleObj, allDataMap, x.Configuration.Arguments)
		convertFormulaResponses(resolved, x.Configuration.Arguments, defs)
	}

	responses := map[string]any{}
	if existing, ok := allParam.GetResponses().(map[string]any); ok && existing != nil {
		for k, v := range existing {
			responses[k] = v
		}
	}
	if len(resolved) > 0 {
		for k, v := range resolved {
			responses[k] = v
		}
	}
	fillMissingResponses(responses, defs)

	nodeCli, cliErr := pushNodeLog(x.nodeLogCli, actMetaData, nodeSpanId, 0, nodeStr, x.nodeName, "success", "info", types.Success, allParam,
		returnValueLogArgs(), responses, nil)
	if cliErr == nil && x.nodeLogCli == nil {
		x.nodeLogCli = nodeCli
	}

	allParam.SetResponses(responses)
	msg.SetData(conv.String(allParam))
	ctx.TellSuccess(msg)
}

// chainResponseDefsKey 链 DSL 中返回值定义的存放键（ruleChain.additionalInfo.root_responses，根链与子链相同）。
const chainResponseDefsKey = "root_responses"

// chainResponseDef 返回值定义项中补零值用到的字段。
type chainResponseDef struct {
	Key  string `json:"key"`
	Type string `json:"type"`
}

// chainResponseDefs 读取当前节点所在链（根链或子链）DSL 中的返回值定义，取不到时返回 nil。
func chainResponseDefs(ctx types.RuleContext) []chainResponseDef {
	if ctx == nil {
		return nil
	}
	chainCtx, ok := ctx.RuleChain().(interface{ Definition() *types.RuleChain })
	if !ok || chainCtx == nil {
		return nil
	}
	def := chainCtx.Definition()
	if def == nil || def.RuleChain.AdditionalInfo == nil {
		return nil
	}
	raw, ok := def.RuleChain.AdditionalInfo[chainResponseDefsKey]
	if !ok || raw == nil {
		return nil
	}
	defs := make([]chainResponseDef, 0)
	if err := conv.Unmarshal(raw, &defs); err != nil {
		return nil
	}
	return defs
}

// fillMissingResponses 返回值定义里有、responses 中还没有的 Key，按定义类型的零值补上，
// 使走任一分支的返回值节点返回的字段都与定义一致。
func fillMissingResponses(responses map[string]any, defs []chainResponseDef) {
	for _, d := range defs {
		key := strings.TrimSpace(d.Key)
		if key == "" {
			continue
		}
		if _, ok := responses[key]; ok {
			continue
		}
		responses[key] = responseZeroValue(strings.TrimSpace(d.Type))
	}
}

// convertFormulaResponses 本节点参数里类型为 formula 的 Key，计算结果按所在链返回值定义里该 Key 的类型转换，
// 使返回值类型与定义一致；定义里没有该 Key、类型为空或 formula 时保留计算结果，转换失败时也保留并记日志。
func convertFormulaResponses(resolved map[string]any, args []*param.BindConfig, defs []chainResponseDef) {
	if len(resolved) == 0 || len(defs) == 0 {
		return
	}
	defTypes := make(map[string]string, len(defs))
	for _, d := range defs {
		key, typ := strings.TrimSpace(d.Key), strings.TrimSpace(d.Type)
		if key == "" || typ == "" || typ == "formula" {
			continue
		}
		defTypes[key] = typ
	}
	for _, a := range args {
		if a == nil || a.Type != "formula" {
			continue
		}
		typ, ok := defTypes[a.Key]
		if !ok {
			continue
		}
		val, ok := resolved[a.Key]
		if !ok {
			continue
		}
		converted, ok := conv.ConvertForTypeString(typ, val)
		if !ok {
			log.Printf("returnValueNode convertFormulaResponses: key %s value %v convert to %s failed", a.Key, val, typ)
			continue
		}
		resolved[a.Key] = converted
	}
}

// responseZeroValue 返回值定义类型对应的零值；不转换（空）与 formula 没有确定类型，返回 nil。
func responseZeroValue(typ string) any {
	switch typ {
	case "string":
		return ""
	case "int64":
		return int64(0)
	case "float64":
		return float64(0)
	case "bool":
		return false
	case "slice":
		return []any{}
	case "map":
		return map[string]any{}
	default:
		return nil
	}
}

func init() {
	Registry.Add(&ReturnValueNode{})
	_ = rulego.Registry.Register(&ReturnValueNode{})
}

// returnValueLogArgs 返回值节点日志的参数：返回值节点只汇总输出，没有自己的参数，日志参数固定为空；
// 整条链的调用入参在入口节点的日志里能看到，这里不再重复记录。
func returnValueLogArgs() map[string]any {
	return map[string]any{}
}
