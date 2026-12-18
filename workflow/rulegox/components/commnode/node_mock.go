package commnode

import (
	"fmt"
	"strings"
	"time"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-utils/templates"
	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
	"github.com/redis/go-redis/v9"
	"github.com/rulego/rulego/api/types"
)

// tryNodeMock 根链草稿调试执行且本节点实例开启了 Mock 时，用 Mock 生成的返回值代替节点的真实执行：
// 写入 steps.<实例ID>（入参照常解析），记录节点日志（event_id=mock），
// 再按 Mock 配置的连接 / 节点的路由条件 / Success 往下走；生成失败走 Failure。
// 返回 true 表示已处理，调用方直接 return；未开启 Mock 时返回 false，节点照常执行。
// nodeLogCli 为节点缓存的日志客户端，首次写日志成功后回填。
func tryNodeMock(ctx types.RuleContext, msg types.RuleMsg, allParam *paramx.FlowContext, nodeID paramx.StepId,
	meta *rulegox.ActivityMetaData, nodeName string, nodeLogCli **redis.Client,
	arguments map[string]any, ruleObj *templates.RuleExprEngine, switchCond string) bool {
	if meta == nil {
		return false
	}
	cfg := nodemock.ConfigFor(ctx.GetContext(), meta.RootChainID, meta.ChainID, meta.CallPath, string(nodeID))
	if cfg == nil {
		return false
	}

	startTime := time.Now()
	nodeSpanId := newNodeSpanID()
	nodeStr := string(nodeID)
	nodeStep := &paramx.Step{
		Arguments:   arguments,
		Status:      paramx.StepStatusPending,
		StartTimeMs: startTime.UnixMilli(),
	}

	failMock := func(err error) bool {
		nodeStep.Status = paramx.StepStatusFail
		nodeStep.EndTimeMs = time.Now().UnixMilli()
		nodeStep.Error = &paramx.ErrorInfo{Code: "500", Message: err.Error(), Stack: err.Error()}
		allParam.SetStep(nodeID, nodeStep)
		msg.SetData(conv.String(allParam))
		pushNodeLogCached(nodeLogCli, meta, nodeSpanId, time.Since(startTime).Milliseconds(), nodeStr, nodeName,
			nodemock.EventID, "error", types.Failure, allParam, arguments, nodeStep.Responses, err)
		ctx.TellFailure(msg, err)
		return true
	}

	responses, err := nodemock.Generate(cfg, arguments)
	if err != nil {
		return failMock(fmt.Errorf("节点 Mock 生成返回值失败: %w", err))
	}
	nodeStep.Responses = responses
	nodeStep.Status = paramx.StepStatusSuccess
	nodeStep.EndTimeMs = time.Now().UnixMilli()
	allParam.SetStep(nodeID, nodeStep)
	msg.SetData(conv.String(allParam))

	stepMap, _ := allParam.StepMaps(nodeID)
	relationType, err := mockRelation(cfg, ruleObj, switchCond, stepMap)
	if err != nil {
		return failMock(err)
	}

	pushNodeLogCached(nodeLogCli, meta, nodeSpanId, time.Since(startTime).Milliseconds(), nodeStr, nodeName,
		nodemock.EventID, "info", relationType, allParam, arguments, responses, nil)
	ctx.TellNext(msg, relationType)
	return true
}

// mockRelation Mock 节点往下走的连接：优先用 Mock 配置的连接；未配置时按节点的路由条件对本节点结果求值；都没有走 Success。
func mockRelation(cfg *nodemock.Config, ruleObj *templates.RuleExprEngine, switchCond string, stepMap map[string]any) (string, error) {
	if rt := strings.TrimSpace(cfg.Relation); rt != "" {
		return rt, nil
	}
	if switchCond = strings.TrimSpace(switchCond); switchCond != "" && ruleObj != nil {
		rt, _, err := routeByCondition(ruleObj, switchCond, stepMap)
		if err != nil {
			return "", fmt.Errorf("路由条件 %s 求值失败: %w", switchCond, err)
		}
		return rt, nil
	}
	return types.Success, nil
}

// pushNodeLogCached 用节点缓存的日志客户端写节点日志，首次写成功后回填缓存（与各节点原有写法一致）。
func pushNodeLogCached(nodeLogCli **redis.Client, metaData *rulegox.ActivityMetaData, nodeSpanId string, durationMs int64,
	nodeID, nodeName, eventID, level, relationType string, payload any, arguments map[string]any, result any, runErr error) {
	cli, err := pushNodeLog(*nodeLogCli, metaData, nodeSpanId, durationMs, nodeID, nodeName, eventID, level, relationType, payload, arguments, result, runErr)
	if err == nil && *nodeLogCli == nil {
		*nodeLogCli = cli
	}
}
