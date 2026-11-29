package commnode

import (
	"context"
	"fmt"
	"time"

	"github.com/magic-lib/go-plat-utils/id-generator/id"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
)

const nodeFailAlertTitle = "[工作流告警] Node 执行失败"

// newNodeSpanID 生成节点一次执行的 span_id：每次执行都是新值（trace_id 由调用方固定，
// 不能再按节点 ID 推导，否则同一节点历次执行的 span 相同，活动日志 node_span_id 无法区分是哪一次）。
// 一次执行内只生成一次，节点日志、传给 worker 的 X-Node-Span-Id、告警都用同一个值。
func newNodeSpanID() string {
	return id.NewUUID()
}

// sendNodeFailAlert 发送 Node 执行失败告警（activity / loop / 子链调用 / 主链调用节点共用）。
func sendNodeFailAlert(meta *rulegox.ActivityMetaData, nodeName, nodeID, spanID string, err error) {
	sendAlert(context.Background(), meta.Project, meta.Env, nodeFailAlertTitle,
		nodeFailAlertContent(meta, nodeName, nodeID, spanID, err, time.Now()))
}

// nodeFailAlertContent 告警正文，字段顺序：项目、环境、流程ID、流程名称、节点ID、节点名称、TraceId、SpanId、错误信息、时间。
func nodeFailAlertContent(meta *rulegox.ActivityMetaData, nodeName, nodeID, spanID string, err error, now time.Time) string {
	return fmt.Sprintf("项目: %s\n环境: %s\n流程ID: %s\n流程名称: %s\n节点ID: %s\n节点名称: %s\nTraceId: %s\nSpanId: %s\n错误信息: %s\n时间: %s",
		meta.Project, meta.Env, meta.RootChainID, meta.RootChainName, nodeID, nodeName, meta.TraceId, spanID, err.Error(),
		now.Format("2006-01-02 15:04:05"))
}
