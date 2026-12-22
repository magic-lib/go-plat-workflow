package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/magic-lib/go-plat-curl/curl"
	"github.com/magic-lib/go-plat-utils/goroutines"
	"github.com/magic-lib/go-plat-utils/id-generator/id"
	"github.com/magic-lib/go-plat-utils/plugins/activity"
	"github.com/magic-lib/go-plat-utils/templates"
	"github.com/magic-lib/go-plat-utils/utils/httputil/param"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/magic-lib/go-plat-workflow/workflow/config"
	"github.com/samber/lo"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/magic-lib/go-plat-utils/utils/httputil"

	mq "github.com/magic-lib/go-plat-mq/mq"
	"github.com/magic-lib/go-plat-utils/conn"
	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/plugins/paramx"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox/components/commnode"
	"github.com/rulego/rulego/api/types"
)

// activityStoreForCommnode commnode 适配所需的最小仓储接口（仅取模板 return_values 用）。
// 用窄接口而非完整 workflow.ActivityStore，以兼容 repo.ActivityRepo（其 Create 返回 (uint,error) 不匹配 ActivityStore 接口）。
type activityStoreForCommnode interface {
	GetByNamespaceName(ctx context.Context, project, actNamespace, actName string) (*ActivityDef, error)
}

// commnodeActivityStoreAdapter 将 activityStoreForCommnode 适配为 commnode.ActivityStoreFetcher，
// 隔离 commnode 对 workflow 包的依赖（避免 commnode -> workflow 循环）。
type commnodeActivityStoreAdapter struct {
	store activityStoreForCommnode
}

func (a commnodeActivityStoreAdapter) GetByNamespaceName(ctx context.Context, project, actNamespace, actName string) (*commnode.ActivityTemplateDef, error) {
	def, err := a.store.GetByNamespaceName(ctx, project, actNamespace, actName)
	if err != nil {
		return nil, err
	}
	return &commnode.ActivityTemplateDef{ReturnValues: def.ReturnValues, AllowNilReturn: def.AllowNilReturn}, nil
}

// nodeLogSaverForCommnode commnode 落库适配所需的最小接口（仅 Create 用）。
// 用窄接口而非完整 repo，隔离 commnode 对 workflow 包内部类型的依赖。
type nodeLogSaverForCommnode interface {
	Create(ctx context.Context, def *NodeLogDef) error
}

// commnodeNodeLogSaverAdapter 将 workflow 层 NodeLogRepo 适配为 commnode.NodeLogSaver：
// 把 commnode.NodeLogDef 转换为 workflow.NodeLogDef 后写入 wf_node_logs。
type commnodeNodeLogSaverAdapter struct {
	repo nodeLogSaverForCommnode
}

// 按字段直接赋值，不走 JSON 序列化：payload/arguments 为空的 RawMessage 时 json.Marshal 会失败，
// conv.String 会退回 %v 文本，conv.Unmarshal 解析失败却不报错，整条日志变成空记录落库。
func (a commnodeNodeLogSaverAdapter) CreateNodeLog(ctx context.Context, def *commnode.NodeLogDef) error {
	if def == nil {
		return nil
	}
	wDef := NodeLogDef{
		ID:                 def.ID,
		Project:            def.Project,
		Env:                def.Env,
		NodeID:             def.NodeID,
		NodeName:           def.NodeName,
		EventID:            def.EventID,
		Level:              def.Level,
		Timestamp:          def.Timestamp,
		DurationMs:         def.DurationMs,
		Payload:            def.Payload,
		Arguments:          def.Arguments,
		Result:             def.Result,
		ErrorMsg:           def.ErrorMsg,
		Error:              def.Error,
		TraceID:            def.TraceID,
		RootChainID:        def.RootChainID,
		RootChainReleaseID: def.RootChainReleaseID,
		SpanID:             def.SpanID,
		ChainID:            def.ChainID,
		CallPath:           def.CallPath,
		ExecID:             def.ExecID,
		RelationType:       def.RelationType,
		CreatedAt:          def.CreatedAt,
	}
	return a.repo.Create(ctx, &wDef)
}

// SetCommnodeNodeLogSaver 将 node 日志落库实现注入到 commnode 组件，
// 使 node 运行日志直接写入 wf_node_logs（无需经过 redis 中转由 collector 消费）。
// 应在 WorkflowService 初始化时（持有 NodeLogRepo 后）调用一次。
func SetCommnodeNodeLogSaver(repo nodeLogSaverForCommnode) {
	commnode.SetNodeLogSaver(commnodeNodeLogSaverAdapter{repo: repo})
}

// SetCommnodeActivityStore 将 activity 模板仓储注入到 commnode 组件，
// 使 ActivityNode 在执行单个 Activity 时能按 ActNamespace+ActName 反查模板的 return_values，
// 进而正确构造 RequestActivity 所需的 returnBindConfig。
// 应在 WorkflowService 初始化时（持有 ActivityRepo 后）调用一次。
func SetCommnodeActivityStore(store activityStoreForCommnode) {
	commnode.SetActivityStore(commnodeActivityStoreAdapter{store: store})
}

// MQ Topic 定义（分布式 worker 订阅这些 topic 执行对应任务）。
const (
	// TopicTestNode 测试单个节点的 topic，worker 端据此加载并执行单个节点。
	TopicTestNode = "workflow:test_node"
	// TopicExecuteRootChain 执行某个 rootChain 的 topic。
	TopicExecuteRootChain = "workflow:execute_root_chain"
)

const (
	ProjectWorkflowInvoke = "/api/project/{project}/env/{env}/workflow/invoke"
	ProjectRedisCfgPath   = "/api/project/{project}/env/{env}/redis-config"
)

// TestNodePayload 测试单个节点时投递到 MQ 的 payload。
// worker 端读取该结构，按 project+node_id 加载节点并以其参数执行。
type TestNodePayload struct {
	// NodeID 被测节点 ID
	NodeID string `json:"node_id"`
	Env    string `json:"env"`
	// NodeDef 节点定义
	NodeDef *NodeDef `json:"node_def"`
	// InputParams 测试时传入的参数（map 形式，key=参数名 value=参数值）
	InputParams map[string]interface{} `json:"input_params"`
	// UseCache 是否复用全局 rulego 引擎池中已存在的同名链（以 node_id 为 key）。
	// true：配置稳定、性能更好（正式/高频复用场景）；false（默认）：每次基于最新配置重建，修改即时生效（测试/开发场景）。
	UseCache bool `json:"use_cache,omitempty"`
}

// ExecuteRootChainPayload 执行某个 rootChain 时投递到 MQ 的 payload。
type ExecuteRootChainPayload struct {
	// Project 项目标识
	Project string `json:"project"`
	// ChainID 根链 ID
	ChainID string `json:"chain_id"`
	// Payload 根链执行输入（JSON 字符串）
	Payload string `json:"payload"`
	// EnvVars 环境变量（可选）
	EnvVars map[string]string `json:"env_vars,omitempty"`
	// UseRelease 是否使用已发布版本
	UseRelease bool `json:"use_release,omitempty"`
}

// MQExecutor 基于 asynq（Redis 后端）的分布式任务执行器。
// 调用方通过 Request 同步投递任务到 MQ，由分布式 worker 执行后实时返回结果。
type MQExecutor struct {
	// Namespace asynq 队列命名空间
	Namespace string
	// Timeout 任务等待超时
	Timeout time.Duration

	// logStore activity 执行日志仓储（直接落库）。为 nil 时执行日志降级跳过（不影响主流程返回）。
	logStore ActivityLogStore

	// envConfigStore 环境配置仓储，用于解析测试/执行所需的 Redis 配置。
	// 为 nil 时 getRedisConfig 返回明确错误（无法定位 redis）。
	envConfigStore EnvConfigStore
}

// Redis2Connect 根据 EnvConfigDef 的 Redis 配置构建 conn.Connect。
func Redis2Connect(redisCfg *RedisConfig) (*conn.Connect, error) {
	if redisCfg == nil || redisCfg.Addr == "" {
		return nil, fmt.Errorf("redis config (addr) is required for MQ execution")
	}
	host := redisCfg.Addr
	port := "6379"
	// Addr 形如 host:port 或 host
	if idx := indexByte(host, ':'); idx >= 0 {
		port = host[idx+1:]
		host = host[:idx]
	}
	return &conn.Connect{
		Driver:   "redis",
		Host:     host,
		Port:     port,
		Username: redisCfg.Username,
		Password: redisCfg.Password,
		Database: fmt.Sprintf("%d", redisCfg.DB),
	}, nil
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// newMQClient 根据 Redis 配置创建 asynq MQ 客户端。
func (e *MQExecutor) newMQClient(redisCfg *RedisConfig) (*mq.AsynqMessageQueue, error) {
	c, err := Redis2Connect(redisCfg)
	if err != nil {
		return nil, err
	}
	cfg := &mq.AsynqMessageQueue{
		Namespace: e.Namespace,
		Timeout:   e.Timeout,
	}
	client, err := mq.NewAsynqMessageQueue(c, cfg)
	if err != nil {
		return nil, fmt.Errorf("create asynq mq client: %w", err)
	}
	return client, nil
}

// TestNodeResultData 测试单个节点时返回的数据，携带执行结果 Data 与本次测试的链路 ID（TraceID）。
// TraceID 用于串联本次测试执行产生的所有 activity 日志（见 wf_activity_logs.trace_id），
// 便于在测试记录中回查完整执行链路。
type TestNodeResultData struct {
	// Data 执行结果（FlowContext / map 等，由具体节点类型决定）
	Arguments    map[string]any `json:"arguments"`
	Response     any            `json:"response"`
	RelationType string         `json:"relation_type"`
	// TraceID 本次测试的分布式追踪 ID
	TraceID string `json:"trace_id"`
	// DurationMs 节点真实执行耗时（毫秒），即 rulegox.StartWorkFlow 调用本身的耗时
	DurationMs int64 `json:"duration_ms"`
}

// TestNode 通过 MQ 同步调用分布式 worker 测试单个节点，返回 worker 执行结果。
func (e *MQExecutor) TestNode(ctx context.Context, payload *TestNodePayload) (*TestNodeResultData, map[string]any, error) {
	if payload == nil || payload.NodeDef == nil {
		return nil, nil, fmt.Errorf("payload or nodeDef is required")
	}
	if payload.NodeDef.Type == common.CondSwitchNodeTypeName {
		resp, err := e.testNodeForCondSwitch(ctx, payload)
		return resp, payload.InputParams, err
	}
	if payload.NodeDef.Type == common.ActivityNodeTypeName {
		resp, err := e.testNodeForActivity(ctx, payload)
		return resp, payload.InputParams, err
	}
	return nil, nil, fmt.Errorf("unsupported node type: %s", payload.NodeDef.Type)
}

// RequestActivity 通过 MQ 同步调用分布式 worker 执行指定 activity，返回 worker 执行结果。
// 该实现复用 TestMQWorkerRequest 的调用方式：
//   - actNamespace / actName 由调用方从 activity 配置（ActivityDef）中获取
//   - params（测试参数）由前端传入
//   - topic 为 activity/{actNamespace}/{actName}，与分布式 worker 端 SubscribeActivity 订阅的 topic 一致
//
// 流程：根据环境 Redis 配置构建连接 -> 创建 MQWorker -> 调用 RequestActivity 同步等待远程监听程序执行。
func (e *MQExecutor) RequestActivity(ctx context.Context, worker *rulegox.MQWorker, actDef *ActivityDef, params map[string]any, logInfo *ActivityLogValue) (*httputil.CommResponse, map[string]any, error) {
	if actDef.ActNamespace == "" || actDef.ActName == "" {
		return nil, params, fmt.Errorf("act_namespace and act_name are required")
	}
	wfWorker, err := NewWfWorkerWithMQWorker(worker)
	if err != nil {
		return nil, params, err
	}
	start := time.Now()
	var headers http.Header
	if logInfo != nil {
		metaData := &rulegox.MetaDataHeader{
			RootChainID: logInfo.RootChainID,
			TraceID:     logInfo.TraceID,
			SpanID:      logInfo.SpanID,
		}
		headers = metaData.ToHeader(headers)
	}

	oldParam := conv.String(params)

	resp, params, err := wfWorker.RequestActivity(ctx, actDef, params, headers)
	durationMs := time.Since(start).Milliseconds()

	// 执行后异步记录 activity 日志（入参 + 结果/错误），由服务端 ActivityCollector 从 redis list 消费落库。
	// 不阻塞主流程返回；网络/redis 异常仅降级记日志，不影响调用方拿结果。
	level := "info"
	errMsg := ""
	if err != nil {
		level = "error"
		errMsg = err.Error()
	}
	rootChainID, traceID, spanID := "", "", actDef.ActivityID
	var attributes any
	if logInfo != nil {
		rootChainID = logInfo.RootChainID
		traceID = logInfo.TraceID
		spanID = logInfo.SpanID
		attributes = logInfo.Attributes
	}
	e.asyncPushLog(worker.Project, worker.Env, actDef.ActNamespace, actDef.ActName,
		level, start.Unix(), durationMs, oldParam, resp, errMsg, rootChainID, traceID, spanID, attributes)

	if err != nil {
		return nil, params, err
	}
	return resp, params, nil
}

// asyncPushLog 异步将一条 activity 执行日志直接落库到 wf_activity_logs（不阻塞调用方）。
// 复用 workflow.ActivityLogStore 接口（与服务端 activity_collector 共用同一仓储），
// logStore 为 nil 时（未注入仓储）直接跳过，日志降级，不影响主流程返回。
func (e *MQExecutor) asyncPushLog(project, env, actNamespace, actName, level string, ts, durationMs int64, payload, result any, errMsg, rootChainID, traceID, spanID string, attributes any) {
	if e.logStore == nil {
		return
	}
	store := e.logStore
	goroutines.GoAsync(func(params ...any) {
		def := &ActivityLogDef{
			Project:      project,
			Env:          env,
			ActNamespace: actNamespace,
			ActName:      actName,
			Level:        level,
			Timestamp:    ts,
			DurationMs:   durationMs,
			Payload:      toLogRawMessage(payload),
			Result:       toLogRawMessage(result),
			ErrorMsg:     errMsg,
			RootChainID:  rootChainID,
			TraceID:      traceID,
			SpanID:       spanID,
			Attributes:   conv.String(attributes),
		}
		if err := store.Create(context.Background(), def); err != nil {
			log.Printf("mq_executor: save activity log failed, err: %v", err)
		}
	})
}

// toLogRawMessage 将任意值转为 json.RawMessage，便于直接存入 ActivityLogDef 的 Payload/Result。
// nil 时返回 nil；已是 json.RawMessage 则原样返回；其余按 JSON 序列化。
func toLogRawMessage(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw
	}
	b := conv.String(v)
	return []byte(b)
}

// feishuAlertSender 飞书自定义机器人告警发送器，实现 commnode.AlertSender。
// webhook 为空时 SendAlert 静默 no-op（即"配置了机器人地址才发"）。
type feishuAlertSender struct {
	webhook string
}

func (s *feishuAlertSender) SendAlert(ctx context.Context, title, content string) {
	if s == nil || s.webhook == "" {
		return
	}
	payload := map[string]any{
		"msg_type": "text",
		"content":  map[string]any{"text": title + "\n\n" + content},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		log.Printf("feishu alert: marshal payload failed: %v", err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.webhook, strings.NewReader(string(body)))
	if err != nil {
		log.Printf("feishu alert: new request failed: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("feishu alert: send failed: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Printf("feishu alert: unexpected status %d", resp.StatusCode)
	}
}

// AlertSender 告警发送能力抽象（与 commnode.AlertSender 同一契约）。
// 在 workflow 包内声明别名，便于包内（如 Activity 离线巡检）按 webhook 构造发送器。
type AlertSender = commnode.AlertSender

// 包级告警发送器：由 SetFeiShuAlertWebhook / SetAlertSender 注入。
// 与 commnode 内的 defaultAlertSender 分开保存，使 workflow 包自身
// （如 Activity 离线巡检）也能主动发送告警。
var (
	alertSender   commnode.AlertSender
	alertSenderMu sync.RWMutex
)

// alertEnvConfigStore 用于解析【环境变量级】告警 webhook（按 project+env 查询环境配置）。
// 由 SetAlertEnvConfigStore 注入；为 nil 时按全局 webhook 处理。
var alertEnvConfigStore EnvConfigStore

// globalAlertWebhook 全局飞书 webhook 兜底（由 SetFeiShuAlertWebhook 注入）。
// 环境未配置各自 webhook 时回落此地址；环境已关闭告警则不发送。
var globalAlertWebhook string

// SetAlertEnvConfigStore 注入环境配置仓储，并同步注入 env-aware 告警发送器，
// 使所有告警（Node 执行失败 / 活动返回 nil 等）均按【环境变量级】告警配置发送。
func SetAlertEnvConfigStore(s EnvConfigStore) {
	alertEnvConfigStore = s
	commnode.SetEnvAlertSender(envAwareAlertSender{})
	rulegox.SetAlertSender(envAwareAlertSender{})
}

// envAwareAlertSender 统一告警发送器：按环境变量级告警配置（EnvConfigDef.AlertConfig）发送。
//   - 环境未配置或 AlertEnabled()==false：不告警（满足"未打开就不告"）。
//   - 环境开启但无 webhook：回落 globalAlertWebhook（旧全局 webhook）。
//   - 环境未配置告警（无 EnvConfigDef）：回落 globalAlertWebhook（兼容旧行为）。
type envAwareAlertSender struct{}

func (envAwareAlertSender) SendAlertForEnv(ctx context.Context, project, env, title, content string) {
	webhook := ""
	if alertEnvConfigStore != nil && project != "" && env != "" {
		if def, err := alertEnvConfigStore.GetByName(ctx, project, env); err == nil && def != nil &&
			def.AlertConfig != nil {
			if !def.AlertConfig.AlertEnabled() {
				// 环境已配置但未开启告警 → 不发送（不回落全局）
				return
			}
			webhook = def.AlertConfig.Webhook
		}
	}
	if webhook == "" {
		webhook = globalAlertWebhook
	}
	if webhook != "" {
		feishuSenderFor(webhook).SendAlert(ctx, title, content)
	}
}

// SetAlertSender 注入默认（全局）告警发送器，供 workflow 包与 commnode 兼容旧全局场景共用。
// 传入 nil 表示清除（回退为静默跳过告警）。env-aware 发送器由 SetAlertEnvConfigStore 注入。
func SetAlertSender(sender commnode.AlertSender) {
	alertSenderMu.Lock()
	alertSender = sender
	alertSenderMu.Unlock()
	commnode.SetAlertSender(sender)
}

// CurrentAlertSender 返回当前注入的告警发送器（未注入返回 nil）。
func CurrentAlertSender() commnode.AlertSender {
	alertSenderMu.RLock()
	defer alertSenderMu.RUnlock()
	return alertSender
}

// SendAlert 异步发送一条告警：未注入发送器时静默跳过（即"配置了机器人地址才发"）。
// 异步执行避免阻塞巡检/业务主流程；内部 recover 防止告警逻辑异常影响业务。
func SendAlert(ctx context.Context, title, content string) {
	s := CurrentAlertSender()
	if s == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("workflow alert: panic when sending alert, title=%s, err=%v", title, r)
			}
		}()
		s.SendAlert(ctx, title, content)
	}()
}

// SetFeiShuAlertWebhook 设置飞书自定义机器人 webhook 地址并注入 commnode 告警发送器。
// webhook 为空时注入的发送器会静默 no-op（即"配置了机器人地址才发"）。
func SetFeiShuAlertWebhook(webhook string) {
	if webhook == "" {
		return
	}
	globalAlertWebhook = webhook
	SetAlertSender(&feishuAlertSender{webhook: webhook})
}

func (e *MQExecutor) BuildWorker(env string, projectName string, redisCfg *RedisConfig) (*rulegox.MQWorker, error) {
	c, err := Redis2Connect(redisCfg)
	if err != nil {
		return nil, err
	}
	return commnode.GetMQWorker(projectName, env, c, func(p, e string, rc *conn.Connect) (*rulegox.MQWorker, error) {
		return rulegox.NewMQWorker(p, e, c)
	})
}

// testNodeForCondSwitch 本地执行 condSwitch 类型节点。
// condSwitch 节点在 rulego 中实际由 commnode.CondSwitchNode（注册 Type 为 "condition"）执行：
// 从消息体（msg.Data 的 JSON）中解析出参数 map，再使用 RuleExprEngine 执行 configuration 中的 condition 表达式，
// 根据结果路由到 True/False 或指定分支。
// 因此这里直接复用 condition_node 组件：将节点以单节点 RuleChain 形式加载到 rulego 引擎执行（ruleNode.Type 用 "condition"），
// 并将前端传入的 InputParams 作为消息体传入（condSwitch 节点从 msg.Data 读取参数，而非 configuration.arguments）。
func (e *MQExecutor) testNodeForCondSwitch(ctx context.Context, payload *TestNodePayload) (*TestNodeResultData, error) {
	if payload.NodeDef.Type != common.CondSwitchNodeTypeName {
		return nil, fmt.Errorf("node type is not %s: %s", common.CondSwitchNodeTypeName, payload.NodeDef.Type)
	}

	// 解析节点配置（condition 表达式存放在 configuration.condition）
	config := make(types.Configuration)
	if len(payload.NodeDef.Configuration) > 0 {
		if err := json.Unmarshal(payload.NodeDef.Configuration, &config); err != nil {
			return nil, fmt.Errorf("parse condSwitch node configuration: %w", err)
		}
	}

	// condSwitch 节点在 rulego 中实际由 commnode.CondSwitchNode 处理（其注册 Type 为 "condition"），
	// 因此单节点 RuleChain 的 type 固定为 "condition"（package commnode 已在文件顶部 import 触发注册）。
	ruleNode := &types.RuleNode{
		Id:            payload.NodeDef.NodeID,
		Type:          payload.NodeDef.Type,
		Name:          payload.NodeDef.Name,
		DebugMode:     payload.NodeDef.DebugMode,
		Configuration: config,
	}

	rootDsl := &types.RuleChain{
		RuleChain: types.RuleChainBaseInfo{
			ID:   ruleNode.Id,
			Name: "condition " + ruleNode.Id,
			Root: true,
		},
		Metadata: types.RuleMetadata{
			Nodes:       []*types.RuleNode{ruleNode},
			Connections: []types.NodeConnection{},
		},
	}

	var (
		relationTypeString string
		execErr            error
		resultParam        *paramx.FlowContext
	)
	flowCtx := paramx.NewFlowContext(ruleNode.Id, id.NewUUID(), payload.InputParams)

	flowCfg := &rulegox.ActivityFlowConfig{
		RootChainDSL: rootDsl,
		FlowContext:  flowCtx,
		IsAsync:      false,
		UseCache:     false,
		EndFunc: func(_ context.Context, relationType string, param *paramx.FlowContext, err error) {
			relationTypeString = relationType
			execErr = err
			resultParam = param
		},
	}

	// RedisConfig 通过 env 解析：按 project+env 从环境配置中查出 redis 配置，
	// 再转换为 rulegox 所需的 *conn.Connect（与 MQ 执行路径共用同一套解析逻辑）。
	redisDef, err := e.getRedisConfig(ctx, payload.NodeDef.Project, payload.Env)
	if err != nil {
		return nil, err
	}
	redisConn, err := Redis2Connect(redisDef)
	if err != nil {
		return nil, err
	}

	metaData := &rulegox.ActivityMetaData{
		RootChainID: ruleNode.Id,
		Env:         payload.Env,
		Project:     payload.NodeDef.Project,
		TraceId:     id.NewUUID(),
		RedisConfig: redisConn,
	}

	execStart := time.Now()
	if err := rulegox.StartWorkFlow(ctx, flowCfg, metaData); err != nil {
		return nil, err
	}
	execMs := time.Since(execStart).Milliseconds()
	if execErr != nil {
		return nil, execErr
	}
	// 节点配置了返回值定义时返回计算出的返回值；未配置时沿用路由结果
	var response any = relationTypeString
	if resultParam != nil {
		if resp, ok := resultParam.GetStepResponse(paramx.StepId(ruleNode.Id)); ok && resp != nil {
			response = resp
		}
	}
	return &TestNodeResultData{
		Arguments:    payload.InputParams,
		Response:     response,
		RelationType: relationTypeString,
		TraceID:      metaData.TraceId,
		DurationMs:   execMs,
	}, nil
}

// testNodeForActivity 本地利用被测节点的全部配置，构建一个「仅包含该 ActivityNode」的单节点规则链，
// 交由 rulegox.StartWorkFlow 在本进程内同步执行：
// 前端传入的 InputParams 作为流程入参（Variables），
// 执行结束后通过 EndFunc 回调拿到 ActivityNode 写回的 ParamCtx，作为测试结果返回。
// 不再走 MQ 远程 worker。
func (e *MQExecutor) testNodeForActivity(ctx context.Context, payload *TestNodePayload) (*TestNodeResultData, error) {
	if payload.NodeDef.Type != common.ActivityNodeTypeName {
		return nil, fmt.Errorf("node type is not %s: %s", common.ActivityNodeTypeName, payload.NodeDef.Type)
	}

	// 解析节点配置（ActivityNode 从 configuration 读取 node_config.activities / arguments 等）
	config := make(types.Configuration)
	if len(payload.NodeDef.Configuration) > 0 {
		if err := conv.Unmarshal(payload.NodeDef.Configuration, &config); err != nil {
			return nil, fmt.Errorf("parse activity node configuration: %w", err)
		}
	}

	// ActivityNode 已在 commnode 包的 init() 中通过 rulego.Registry.Register 注册
	// （Type 为 common.ActivityNodeTypeName），故单节点 RuleChain 的 type 固定使用该注册名。
	ruleNode := &types.RuleNode{
		Id:            payload.NodeDef.NodeID,
		Type:          payload.NodeDef.Type,
		Name:          payload.NodeDef.Name,
		DebugMode:     payload.NodeDef.DebugMode,
		Configuration: config,
	}

	rootDsl := &types.RuleChain{
		RuleChain: types.RuleChainBaseInfo{
			ID:   ruleNode.Id,
			Name: "activity " + ruleNode.Id,
			Root: true,
		},
		Metadata: types.RuleMetadata{
			Nodes:       []*types.RuleNode{ruleNode},
			Connections: []types.NodeConnection{},
		},
	}

	var (
		resultParam        *paramx.FlowContext
		relationTypeString string
		execErr            error
	)

	if len(payload.NodeDef.Params) > 0 {
		var bindConfig = make([]*param.BindConfig, 0)
		err := conv.Unmarshal(string(payload.NodeDef.Params), &bindConfig)
		if err == nil && len(bindConfig) > 0 {
			ruleObj := templates.NewRuleExprEngine()
			lo.ForEach(bindConfig, func(item *param.BindConfig, index int) {
				if conv.String(item.Value) == "" {
					item.Value = payload.InputParams[item.Key]
				}
			})
			payload.InputParams = commnode.GetActivityParam(ruleObj, payload.InputParams, bindConfig)
		}
	}

	flowCtx := paramx.NewFlowContext(ruleNode.Id, id.NewUUID(), payload.InputParams)

	flowCfg := &rulegox.ActivityFlowConfig{
		RootChainDSL: rootDsl,
		FlowContext:  flowCtx,
		IsAsync:      false,
		UseCache:     false,
		EndFunc: func(_ context.Context, relationType string, param *paramx.FlowContext, err error) {
			resultParam = param
			relationTypeString = relationType
			execErr = err
		},
	}
	// RedisConfig 通过 env 解析：按 project+env 从环境配置中查出 redis 配置，
	// 再转换为 rulegox 所需的 *conn.Connect（与 MQ 执行路径共用同一套解析逻辑）。
	redisDef, err := e.getRedisConfig(ctx, payload.NodeDef.Project, payload.Env)
	if err != nil {
		return nil, err
	}
	redisConn, err := Redis2Connect(redisDef)
	if err != nil {
		return nil, err
	}

	metaData := &rulegox.ActivityMetaData{
		RootChainID: ruleNode.Id,
		Env:         payload.Env,
		Project:     payload.NodeDef.Project,
		TraceId:     id.NewUUID(),
		RedisConfig: redisConn,
	}

	execStart := time.Now()
	if err = rulegox.StartWorkFlow(ctx, flowCfg, metaData); err != nil {
		return nil, err
	}
	execMs := time.Since(execStart).Milliseconds()
	if execErr != nil {
		return nil, execErr
	}

	if resultParam == nil {
		resultParam = new(paramx.FlowContext)
	}

	arguments := make(map[string]any)
	var response any
	for _, v := range resultParam.Steps {
		arguments = v.Arguments
		response = v.Responses
	}
	resultParam.Arguments = arguments
	resultParam.Responses = response
	return &TestNodeResultData{
		Arguments:    arguments,
		Response:     response,
		RelationType: relationTypeString,
		TraceID:      metaData.TraceId,
		DurationMs:   execMs,
	}, nil
}

// getRedisConfig 从环境配置中解析出执行所需的 Redis 配置。
// 与 WorkflowService.getRedisConfig 语义一致：env 必填，按 project+env 查询环境配置，
// 并校验其 RedisConfig.Addr 非空；未注入 envConfigStore 时返回明确错误。
func (e *MQExecutor) getRedisConfig(ctx context.Context, project, env string) (*RedisConfig, error) {
	if env == "" {
		return nil, fmt.Errorf("env is required to resolve redis config")
	}
	if e.envConfigStore == nil {
		return nil, fmt.Errorf("env config store is not injected into MQExecutor, cannot resolve redis config for env %q", env)
	}
	envDef, err := e.envConfigStore.GetByName(ctx, project, env)
	if err != nil {
		return nil, fmt.Errorf("env config %q not found: %w", env, err)
	}
	if envDef.RedisConfig == nil || envDef.RedisConfig.Addr == "" {
		return nil, fmt.Errorf("env config %q has no redis config (addr is empty)", env)
	}
	return envDef.RedisConfig, nil
}

// NewMQExecutorWithLogAndEnv 同时注入日志仓储与环境配置仓储。
func NewMQExecutorWithLogAndEnv(logStore ActivityLogStore, envConfigStore EnvConfigStore) *MQExecutor {
	return &MQExecutor{
		Namespace:      "workflow",
		Timeout:        config.DefaultTimeout,
		logStore:       logStore,
		envConfigStore: envConfigStore,
	}
}
func getSignMap(secret string) map[string]any {
	timestamp := time.Now().Unix()
	sign := httputil.GenFeiShuSign(timestamp, secret)
	return map[string]any{
		"sign":      sign,
		"timestamp": timestamp,
	}
}

// NewWfWorkerFromRedisConfigAPI 通过配置中心接口（domain + 项目 + 环境）获取 Redis 配置，并据此创建 WfWorker。
func NewWfWorkerFromRedisConfigAPI(ctx context.Context, project, env string, domain string, apiToken string) (*WfWorker, error) {
	if project == "" || env == "" {
		return nil, fmt.Errorf("project, env is empty")
	}
	if domain == "" || apiToken == "" {
		return nil, fmt.Errorf("domain, apiToken is empty")
	}

	jsonMapTemp := templates.NewJsonMapTemplate("{", "}")
	newUrl, err := jsonMapTemp.ReplacePath(ProjectRedisCfgPath, map[string]any{
		"project": project,
		"env":     env,
	})
	if err != nil {
		return nil, err
	}
	newUrl = fmt.Sprintf("%s%s", domain, newUrl)
	resp := curl.NewClient().NewRequest(&curl.Request{
		Url:    newUrl,
		Data:   getSignMap(apiToken),
		Method: http.MethodPost,
	}).Submit(ctx)
	if resp.Error != nil {
		return nil, resp.Error
	}
	respData, err := parseCommResponse(resp, "get redis config")
	if err != nil {
		return nil, err
	}

	if respData.Code != 0 {
		return nil, fmt.Errorf("%s", respData.Message)
	}
	redisCfg := new(RedisConfig)
	err = conv.Unmarshal(respData.Data, redisCfg)
	if err != nil {
		return nil, err
	}
	redisConnCfg, err := Redis2Connect(redisCfg)
	if err != nil {
		return nil, err
	}
	w, err := NewWfWorker(project, env, redisConnCfg)
	if err != nil {
		return nil, err
	}
	return w, nil
}

// InvokeRequest 对外调用接口入参：通过 project + chain_key 执行发布在线的根链。
type InvokeRequest struct {
	ChainKey string         `json:"chain_key"`
	Metadata InvokeMetadata `json:"metadata"`
	Payload  map[string]any `json:"payload"`
	Result   any            `json:"-"`
}

type InvokeMetadata struct {
	TraceID string `json:"trace_id"`
	IsAsync bool   `json:"is_async"`
	// NoWait 为 true 时，平台检查通过（根链已发布、入参齐全等）后立即返回 trace_id，流程在后台执行，
	// 执行失败不会返回给调用方，需按 trace_id 查日志。默认 false：等流程执行完再返回。
	// 注意 IsAsync 仍会等流程执行完；依赖多条流程先后顺序的调用方不要用 NoWait。
	NoWait bool `json:"no_wait,omitempty"`
}

// parseCommResponse 校验 workflow 平台接口（执行流程、取 Redis 配置）的应答：HTTP 状态码须为 2xx，响应体须是带 code 字段的 JSON。
// 直接 conv.Unmarshal 到结构体时，空串不报错、缺 code 时停在默认值 0，会被当成成功（如网关返回 502 页面），所以这里逐项校验。
// apiName 用于错误信息，标明是哪个接口。
func parseCommResponse(resp *curl.Response, apiName string) (*httputil.CommResponse, error) {
	body := strings.TrimSpace(resp.Response)
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("%s http status %d: %s", apiName, resp.StatusCode, truncateForErr(body, 200))
	}
	if body == "" {
		return nil, fmt.Errorf("%s 响应体为空", apiName)
	}
	// 先解析到 map：非 JSON 会报错，且能区分 code 字段是否存在（直接解析到结构体时缺 code 与 code=0 分不出来）
	probe := map[string]any{}
	if err := conv.Unmarshal(body, &probe); err != nil {
		return nil, fmt.Errorf("%s 响应解析失败: %w, body: %s", apiName, err, truncateForErr(body, 200))
	}
	if _, ok := probe["code"]; !ok {
		return nil, fmt.Errorf("%s 响应缺少 code 字段: %s", apiName, truncateForErr(body, 200))
	}
	respData := new(httputil.CommResponse)
	if err := conv.Unmarshal(probe, respData); err != nil {
		return nil, fmt.Errorf("%s 响应解析失败: %w", apiName, err)
	}
	return respData, nil
}

// truncateForErr 截断写进错误信息的响应体，避免整页 HTML 进日志。
func truncateForErr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// InvokeWorkerFlowAPI 直接执行流程
func InvokeWorkerFlowAPI(ctx context.Context, project, env string, domain string, apiToken string, invokeRequest *InvokeRequest) (any, error) {
	if project == "" || env == "" {
		return nil, fmt.Errorf("project, env is empty")
	}
	if domain == "" || apiToken == "" {
		return nil, fmt.Errorf("domain, apiToken is empty")
	}
	if invokeRequest == nil {
		return nil, fmt.Errorf("invokeRequest is nil")
	}
	if invokeRequest.Result != nil {
		invokeRequest.Metadata.IsAsync = false // 如果需要返回值，这里就必须为false，才能准确拿到返回
		invokeRequest.Metadata.NoWait = false
	}

	jsonMapTemp := templates.NewJsonMapTemplate("{", "}")
	newUrl, err := jsonMapTemp.ReplacePath(ProjectWorkflowInvoke, map[string]any{
		"project": project,
		"env":     env,
	})
	if err != nil {
		return nil, err
	}
	newUrl = fmt.Sprintf("%s%s", domain, newUrl)

	postData := map[string]any{}
	err = conv.Unmarshal(invokeRequest, &postData)
	if err != nil {
		return nil, err
	}

	newMap := getSignMap(apiToken)
	for k, v := range newMap {
		postData[k] = v
	}

	timeNow := time.Now()

	resp := curl.NewClient().NewRequest(&curl.Request{
		Url:    newUrl,
		Data:   postData,
		Method: http.MethodPost,
	}).Submit(ctx)
	costTime := time.Since(timeNow).Milliseconds()

	if resp.Error != nil {
		return nil, resp.Error
	}
	respData, err := parseCommResponse(resp, "invoke workflow")
	if err != nil {
		return nil, err
	}
	respData.Time = costTime
	if respData.Code != 0 {
		return nil, fmt.Errorf("%s", respData.Message)
	}
	// 若调用方提供了 Result 出参指针，则把返回值填充进去（调用方可直接读取，无需再用返回值类型断言）。
	if invokeRequest.Result != nil {
		if m, ok := respData.Data.(map[string]any); ok {
			if resp2, ok := m[activity.Responses]; ok {
				if resp2 != nil {
					_ = conv.Unmarshal(resp2, invokeRequest.Result)
				}
			}
		}
	}
	return respData.Data, nil
}
