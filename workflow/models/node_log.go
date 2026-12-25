package models

import (
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// NodeLogModel node 运行日志持久化模型，对应 wf_node_logs 表。
// 由管理端收集器从 redis（workflow:node:log:<namespace>）消费 node 上报的入参/返回值后写入，
// 供前端按 node 查看与检索执行情况。
type NodeLogModel struct {
	// 主键为 (id, project, ts)：按「项目 + 周」分区要求分区列都在主键里；老表主键仍是 id，转换见 docs/log_partition.md
	ID          uint   `gorm:"primaryKey;autoIncrement;index:idx_nl_proj_id,priority:2" json:"id"`
	Project     string `gorm:"primaryKey;column:project;type:varchar(128);not null;index:idx_node_proj;index:idx_nl_proj_created,priority:1;index:idx_nl_proj_id,priority:1" json:"project"`
	Env         string `gorm:"column:env;type:varchar(128);not null" json:"env"`
	NodeID      string `gorm:"column:node_id;type:varchar(255);not null;index:idx_node_proj" json:"node_id"`
	NodeName    string `gorm:"column:node_name;type:varchar(255);not null" json:"node_name"`
	EventID     string `gorm:"column:event_id;type:varchar(500);index:event_id,length:191" json:"event_id"`
	Level       string `gorm:"column:level;type:varchar(16);not null;index" json:"level"`
	Timestamp   int64  `gorm:"primaryKey;autoIncrement:false;column:ts;not null;index" json:"timestamp"`
	DurationMs  int64  `gorm:"column:duration_ms" json:"duration_ms"`
	Payload     string `gorm:"column:payload;type:json" json:"payload"`
	Arguments   string `gorm:"column:arguments;type:json" json:"arguments"`
	Result      string `gorm:"column:result;type:text" json:"result"`
	ErrorMsg    string `gorm:"column:error_msg;type:text" json:"error_msg"`
	TraceID     string `gorm:"column:trace_id;type:varchar(128);index;default:''" json:"trace_id"`
	RootChainID string `gorm:"column:root_chain_id;type:varchar(128);index;default:''" json:"root_chain_id"`
	// RootChainReleaseID 本次执行对应的根链发布版本标识（形如 R000005@3），用于追溯当时执行的是哪个发布版本。
	RootChainReleaseID string `gorm:"column:root_chain_release_id;type:varchar(128);index;default:''" json:"root_chain_release_id"`
	SpanID             string `gorm:"column:span_id;type:varchar(128);index;default:''" json:"span_id"`
	RelationType       string `gorm:"column:relation_type;type:varchar(500);default:'';index:relation_type,length:191" json:"relation_type"`
	// ChainID 节点实际所在的链：主链节点为根链 ID，子链里的节点为子链 ID。
	ChainID string `gorm:"column:chain_id;type:varchar(128);index;default:''" json:"chain_id"`
	// CallPath 子链调用路径（调用子链的子链节点实例 ID，嵌套用 "/" 拼接）；主链节点为空。
	CallPath string `gorm:"column:call_path;type:varchar(500);default:''" json:"call_path"`
	// ExecID 本次执行的唯一 ID（每次流程启动生成），同一次执行的节点日志共用，统计按它划分执行；上线前的旧数据为空。
	// 不建索引：正式库该表数百万行，AutoMigrate 启动时建索引耗时长；统计本身是全表扫描分组用不上索引。
	ExecID string `gorm:"column:exec_id;type:varchar(64);default:''" json:"exec_id"`
	// 索引说明（日志量大时的主要查询）：
	//   idx_nl_created      每日按 created_at 清理过期日志
	//   idx_nl_proj_created 按项目 + 日期统计访问量/错误量
	//   idx_nl_proj_id      日志列表按项目查看最新记录（按 id 倒序分页）
	CreatedAt time.Time `gorm:"index:idx_nl_created;index:idx_nl_proj_created,priority:2" json:"created_at"`
}

// TableName 返回表名。
func (NodeLogModel) TableName() string {
	return "wf_node_logs"
}

// ToDef 将数据库模型转换为 NodeLogDef。
func (m *NodeLogModel) ToDef() *workflow.NodeLogDef {
	return &workflow.NodeLogDef{
		ID:                 m.ID,
		Project:            m.Project,
		Env:                m.Env,
		NodeID:             m.NodeID,
		NodeName:           m.NodeName,
		EventID:            m.EventID,
		Level:              m.Level,
		Timestamp:          m.Timestamp,
		DurationMs:         m.DurationMs,
		Payload:            safeRawMessage(m.Payload),
		Arguments:          safeRawMessage(m.Arguments),
		Result:             m.Result,
		ErrorMsg:           m.ErrorMsg,
		TraceID:            m.TraceID,
		RootChainID:        m.RootChainID,
		RootChainReleaseID: m.RootChainReleaseID,
		SpanID:             m.SpanID,
		RelationType:       m.RelationType,
		ChainID:            m.ChainID,
		CallPath:           m.CallPath,
		ExecID:             m.ExecID,
		CreatedAt:          m.CreatedAt,
	}
}

// FromDef 从 NodeLogDef 填充模型字段。
func (m *NodeLogModel) FromDef(def *workflow.NodeLogDef) {
	m.Project = def.Project
	m.Env = def.Env
	m.NodeID = def.NodeID
	m.NodeName = def.NodeName
	m.EventID = def.EventID
	m.Level = def.Level
	m.Timestamp = def.Timestamp
	m.DurationMs = def.DurationMs
	m.Payload = jsonColumnValue(def.Payload)
	m.Arguments = jsonColumnValue(def.Arguments)
	m.Result = def.Result
	m.ErrorMsg = def.ErrorMsg
	m.TraceID = def.TraceID
	m.RootChainID = def.RootChainID
	m.RootChainReleaseID = def.RootChainReleaseID
	m.SpanID = def.SpanID
	m.RelationType = def.RelationType
	m.ChainID = def.ChainID
	m.CallPath = def.CallPath
	m.ExecID = def.ExecID
}
