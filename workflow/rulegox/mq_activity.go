package rulegox

import (
	"context"
	"fmt"
	"github.com/magic-lib/go-plat-utils/cond"
	"github.com/magic-lib/go-plat-utils/id-generator/id"
	"github.com/magic-lib/go-plat-utils/plugins/activity"
	"github.com/magic-lib/go-plat-utils/templates"
	"github.com/magic-lib/go-plat-utils/utils/httputil"
	"github.com/magic-lib/go-plat-workflow/workflow/config"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/samber/lo"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/magic-lib/go-plat-utils/conn"
	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/utils"
	"github.com/redis/go-redis/v9"
	"log"

	mq "github.com/magic-lib/go-plat-mq/mq"

	"github.com/hibiken/asynq"
)

const (
	workflowTopic = "workflow"
	activityTopic = "activity"
	maxLogsSize   = 10000

	// 心跳上报间隔：每 10s 统一上报一次，多个 actName 只需一次 HSET 即可完成，减少请求量
	heartbeatInterval = 10 * time.Second
	// heartbeatSoonDelay 新注册 activity 后多久立即上报一次心跳（合并同一批注册），不用等第一个 10s 周期
	heartbeatSoonDelay = 200 * time.Millisecond

	// MQ worker 空闲轮询 Redis 取任务的间隔；越小任务入队→被消费延迟越低，但 Redis 轻量轮询压力越大。
	mqWorkerTaskCheckInterval = 100 * time.Millisecond
	// 生产者侧结果兜底轮询间隔（Pub/Sub 偶发丢失时退化等待），调小缩短退化路径等待。
	mqWorkerPollInterval = 50 * time.Millisecond
	// worker 并发数，与 go-plat-mq 默认保持一致。
	mqWorkerConcurrency = 50

	// HeartbeatKeyPrefix ActivityLogKeyPrefix  Redis key 约定（服务端按相同命名读取）：
	//   心跳：workflow:heartbeat:<namespace>   —— Hash，field=actName，value=最近心跳时间戳(秒)
	//   日志：workflow:activity:log:<namespace> —— List，element 为 activityLogRecord 的 JSON
	//   namespace 即 getMQNamespace 生成的项目+环境标识
	HeartbeatKeyPrefix   = "workflow:heartbeat:"
	ActivityLogKeyPrefix = "workflow:activity:log:"
	// NodeLogKeyPrefix node 运行日志的 Redis list key 前缀，element 为 nodeLogRecord 的 JSON。
	// 与活动日志同源：管理端 collector 消费后落库 wf_node_logs。
	NodeLogKeyPrefix     = "workflow:node:log:"
	HeaderTraceIdKey     = "X-Trace-Id"
	HeaderSpanIdKey      = "X-Span-Id"
	HeaderRootChainIdKey = "X-Root-Chain-Id"
	HeaderNodeSpanIdKey  = "X-Node-Span-Id"
)

type MetaDataHeader struct {
	RootChainID string         `json:"root_chain_id"`
	TraceID     string         `json:"trace_id"`
	SpanID      string         `json:"span_id"`
	NodeSpanID  string         `json:"node_span_id"`
	Attributes  map[string]any `json:"attributes"`
}

func (m *MetaDataHeader) FromHeader(header http.Header) *MetaDataHeader {
	m.RootChainID = header.Get(HeaderRootChainIdKey)
	m.TraceID = header.Get(HeaderTraceIdKey)
	m.SpanID = header.Get(HeaderSpanIdKey)
	m.NodeSpanID = header.Get(HeaderNodeSpanIdKey)
	return m
}

func (m *MetaDataHeader) ToHeader(header http.Header) http.Header {
	if header == nil {
		header = http.Header{}
	}
	header.Set(HeaderRootChainIdKey, m.RootChainID)
	header.Set(HeaderTraceIdKey, m.TraceID)
	header.Set(HeaderSpanIdKey, m.SpanID)
	header.Set(HeaderNodeSpanIdKey, m.NodeSpanID)
	return header
}

// activityLogRecord 单次 activity 执行日志，序列化后写入 redis list，
// 由服务端消费并落库到对应 activity 的日志表。
type activityLogRecord struct {
	Project      string `json:"project"`       // 项目名
	Env          string `json:"env"`           // 环境
	ActNamespace string `json:"act_namespace"` // 活动命名空间
	ActName      string `json:"act_name"`      // 活动名称
	EventID      string `json:"event_id"`      // 消息/链路 ID
	Level        string `json:"level"`         // info / error
	Timestamp    int64  `json:"timestamp"`     // 日志时间戳（秒）
	DurationMs   int64  `json:"duration_ms"`   // 执行耗时（毫秒）
	Payload      any    `json:"payload,omitempty"`
	Result       any    `json:"result,omitempty"`
	Error        string `json:"error,omitempty"`
	RootChainID  string `json:"root_chain_id,omitempty"`
	TraceID      string `json:"trace_id,omitempty"`
	SpanID       string `json:"span_id,omitempty"`
	NodeSpanID   string `json:"node_span_id,omitempty"`
	Attributes   string `json:"attributes,omitempty"`
}

// MQWorker 分布式任务执行端（worker）。
// 部署在分布式节点上，订阅 workflow 相关的 topic，收到任务后实际执行节点或 rootChain，
// 并将结果（或错误）通过 asynq 的 ResultWriter 回写给调用方（mq.Request 同步等待）。
//
// 使用方式（在 worker 进程启动处）：
//
//	w, err := workflow.NewMQWorker(db, redisCfg)
//	if err != nil { panic(err) }
//	defer w.Stop()
type MQWorker struct {
	mqClient *mq.AsynqMessageQueue
	Project  string
	Env      string

	// 自建 redis 客户端，用于心跳上报与执行日志写入（与 MQ 共用同一 redis 实例）
	redisCli *redis.Client

	// 心跳注册表：key = actNamespace|actName，value = 注册信息
	hbMu       sync.Mutex
	heartbeats map[string]*activityHeartbeat
	hbStarted  bool
	hbCancel   chan struct{}
	// hbSoonTimer 新注册 activity 后的立即上报（防抖合并）：启动时连续注册几十个 activity 只上报一次
	hbSoonTimer *time.Timer
}

// activityHeartbeat 心跳注册项
type activityHeartbeat struct {
	ActNamespace string
	ActName      string
}

// NewMQWorker 创建 MQ worker，内部构建 asynq 消费端
func NewMQWorker(projectName, env string, redisCfg *conn.Connect) (*MQWorker, error) {
	cfg := &mq.AsynqMessageQueue{
		Namespace:    GetMQNamespace(projectName, env), //项目+环境命名空间
		Timeout:      config.DefaultTimeout,
		PollInterval: mqWorkerPollInterval,
		ServerConfig: &asynq.Config{
			Concurrency:       mqWorkerConcurrency,
			TaskCheckInterval: mqWorkerTaskCheckInterval,
		},
	}
	client, err := mq.NewAsynqMessageQueue(redisCfg, cfg)
	if err != nil {
		return nil, fmt.Errorf("create asynq mq client for worker: %w", err)
	}
	w := &MQWorker{
		mqClient:   client,
		Project:    projectName,
		Env:        env,
		heartbeats: make(map[string]*activityHeartbeat),
		hbCancel:   make(chan struct{}),
	}
	// 自建 redis 客户端（心跳与日志共用）；失败不阻断主流程，仅降级
	if rc, rErr := NewRedisClient(redisCfg); rErr != nil {
		log.Println("mq_worker: init redis client failed, heartbeat/log disabled")
	} else {
		w.redisCli = rc
	}
	return w, nil
}

// NewRedisClient 基于 conn.Connect 构建 go-redis 客户端（导出供 commnode 等组件复用，上报 node 运行日志到 redis）。
func NewRedisClient(redisCfg *conn.Connect) (*redis.Client, error) {
	if redisCfg == nil || redisCfg.Host == "" || redisCfg.Port == "" {
		return nil, fmt.Errorf("redis config error")
	}
	db := 0
	if redisCfg.Database != "" {
		if n, err := strconv.Atoi(redisCfg.Database); err == nil {
			db = n
		}
	}
	opt := &redis.Options{
		Addr:     fmt.Sprintf("%s:%s", redisCfg.Host, redisCfg.Port),
		Username: redisCfg.Username,
		Password: redisCfg.Password,
		DB:       db,
	}
	cli := redis.NewClient(opt)
	if err := cli.Ping(context.Background()).Err(); err != nil {
		_ = cli.Close()
		return nil, err
	}
	return cli, nil
}

// SubscribeActivity 订阅指定 activity 并注册处理函数。
// 注册成功后：
//  1. 该 actName 加入心跳注册表，由统一的后台协程每 10s 上报一次心跳（多 actName 仅一次 HSET）。
//  2. mqHandler 每次被调用都会向 redis 写入一条执行日志，供服务端采集落库。
func (w *MQWorker) SubscribeActivity(actNamespace, actName string, handler utils.ContextAnyHandler) error {
	methodTopic := getActivityTopic(actNamespace, actName)
	mqHandler := func(ctx context.Context, event *mq.Event) (any, error) {
		start := time.Now()

		resp, herr := handler(ctx, event.Payload)

		durationMs := time.Since(start).Milliseconds()

		attributes := map[string]any{
			"activity_namespace": actNamespace,
			"activity_name":      actName,
			"topic":              methodTopic,
			"event":              event,
			"desc":               "原子方法，payload和result为原子方法的参数，查看是否正确",
		}

		if herr != nil {
			// 执行失败记一条 error 日志
			w.pushActivityLog(actNamespace, actName, event, "error", start.Unix(), durationMs, event.Payload, resp, herr.Error(), attributes)
		} else {
			w.pushActivityLog(actNamespace, actName, event, "info", start.Unix(), durationMs, event.Payload, resp, "", attributes)
		}
		return resp, herr
	}
	if err := w.mqClient.Subscribe(methodTopic, mqHandler); err != nil {
		return err
	}

	// 注册成功：加入心跳列表，并（首次）启动统一心跳上报协程
	w.registerHeartbeat(actNamespace, actName)
	return nil
}

// Start 在所有 SubscribeActivity 调用完成后启动消费端 server。
// 由于每个 activity 现在使用独立的 asynq 队列（namespace:activity/...），
// 必须等全部注册完、队列集合确定后再启动，才能消费到各自的任务。
func (w *MQWorker) Start() error {
	return w.mqClient.Start()
}

// registerHeartbeat 将 activity 加入心跳注册表，首次注册时启动后台上报协程
func (w *MQWorker) registerHeartbeat(actNamespace, actName string) {
	w.hbMu.Lock()
	key := w.getActivityKey(&activityHeartbeat{
		ActNamespace: actNamespace,
		ActName:      actName,
	})
	if _, ok := w.heartbeats[key]; !ok {
		w.heartbeats[key] = &activityHeartbeat{ActNamespace: actNamespace, ActName: actName}
		// 新注册的 activity 立即上报一次心跳（防抖合并同一批注册），平台马上就能看到在线，
		// 不用等心跳协程的第一个 10s 周期
		if w.hbSoonTimer == nil {
			w.hbSoonTimer = time.AfterFunc(heartbeatSoonDelay, func() {
				w.hbMu.Lock()
				w.hbSoonTimer = nil
				w.hbMu.Unlock()
				w.reportHeartbeatOnce()
			})
		}
	}
	if !w.hbStarted {
		w.hbStarted = true
		go w.heartbeatLoop()
	}
	w.hbMu.Unlock()
}

// heartbeatLoop 每 10s 统一上报一次心跳：用一个 HSET 写入所有已注册 actName 的当前时间戳，
// 多个 actName 只需一次网络请求即可完成。
func (w *MQWorker) heartbeatLoop() {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.hbCancel:
			return
		case <-ticker.C:
			w.reportHeartbeatOnce()
		}
	}
}

func (w *MQWorker) getActivityKey(hb *activityHeartbeat) string {
	return hb.ActNamespace + "|" + hb.ActName
}

// reportHeartbeatOnce 单次上报：将所有已注册 actName 的时间戳批量写入同一个 hash key
func (w *MQWorker) reportHeartbeatOnce() {
	if w.redisCli == nil {
		return
	}
	w.hbMu.Lock()
	if len(w.heartbeats) == 0 {
		w.hbMu.Unlock()
		return
	}
	fields := make(map[string]any, len(w.heartbeats))
	now := time.Now().Unix()
	for _, hb := range w.heartbeats {
		key := w.getActivityKey(hb)
		fields[key] = now
	}
	w.hbMu.Unlock()

	key := HeartbeatKeyPrefix + GetMQNamespace(w.Project, w.Env)
	if err := w.redisCli.HSet(context.Background(), key, fields).Err(); err != nil {
		log.Println("mq_worker: report heartbeat failed")
		return
	}
	// 设置过期时间，避免 worker 异常退出后心跳永远残留（2 个周期 + 缓冲）
	_ = w.redisCli.Expire(context.Background(), key, heartbeatInterval*3).Err()
}

// pushActivityLog 向 redis list 推送一条 activity 执行日志（服务端消费后落库）。
// rootChainID 为根链 ID（可为空）；attributes 为动态附加属性（任意可序列化对象，可为 nil）。
// trace_id / span_id 优先从 event.Headers 中的 Trace-Id / Span-Id 提取（worker 发送时已注入）。
func (w *MQWorker) pushActivityLog(actNamespace, actName string, event *mq.Event, level string, ts, durationMs int64, payload, result any, errMsg string, attributes any) {
	if w.redisCli == nil {
		return
	}
	if event == nil {
		return
	}
	metaData := new(MetaDataHeader).FromHeader(event.Headers)
	if metaData.SpanID == "" {
		metaData.SpanID = event.Id
	}

	rec := activityLogRecord{
		Project:      w.Project,
		Env:          w.Env,
		ActNamespace: actNamespace,
		ActName:      actName,
		EventID:      eventIdOf(event),
		Level:        level,
		Timestamp:    ts,
		DurationMs:   durationMs,
		Payload:      payload,
		Result:       result,
		Error:        errMsg,
		RootChainID:  metaData.RootChainID,
		TraceID:      metaData.TraceID,
		SpanID:       metaData.SpanID,
		NodeSpanID:   metaData.NodeSpanID,
		Attributes:   conv.String(attributes),
	}
	key := ActivityLogKeyPrefix + GetMQNamespace(w.Project, w.Env)
	pipe := w.redisCli.Pipeline()
	pipe.RPush(context.Background(), key, conv.String(rec))
	// 只保留最新 10000 条，超出自动砍掉旧数据，数字按需调整
	pipe.LTrim(context.Background(), key, 0-maxLogsSize, -1)
	_, err := pipe.Exec(context.Background())
	if err != nil {
		log.Println("mq_worker: push activity log failed, err:", err)
	}
}

// eventIdOf 安全获取 event 的 ID
func eventIdOf(event *mq.Event) string {
	if event == nil {
		return ""
	}
	return event.Id
}

// Warmup 预热同步调用 Activity 所需的 MQ 连接（结果订阅 + 投递连接），可重复调用，也可定时调用保活。
func (w *MQWorker) Warmup(ctx context.Context) error {
	if w == nil || w.mqClient == nil {
		return fmt.Errorf("mq worker is not initialized")
	}
	return w.mqClient.Warmup(ctx)
}

func (w *MQWorker) requestOneActivity(ctx context.Context, actNamespace, actName string, params any, headers http.Header) (*httputil.CommResponse, error) {
	methodTopic := getActivityTopic(actNamespace, actName)
	resp, err := w.mqClient.Request(ctx, &mq.Event{
		Id:      id.NewUUID(),
		Topic:   methodTopic,
		Payload: params,
		Headers: headers,
	})
	if err != nil {
		return nil, err
	}
	// 没拿到响应按失败处理：返回 (nil, nil) 会让调用方直接访问 resp.Data 时空指针
	if resp == nil {
		return nil, fmt.Errorf("activity %s/%s returned empty response", actNamespace, actName)
	}
	ev := new(mq.Event)
	err = conv.Unmarshal(resp.Params, ev)
	if err == nil {
		resp.Params = ev
	}
	return resp, nil
}

// ActivityRequestOptions 调用活动时的可选项。
type ActivityRequestOptions struct {
	// AllowNilReturn 为 true 时，活动返回 nil 不按错误处理，而是 new 一个空对象（或返回值类型的零值）继续处理。
	AllowNilReturn bool
}

// RequestActivity 订阅指定 topic 并注册处理函数。
func (w *MQWorker) RequestActivity(ctx context.Context, act *activity.Activity, params any, headers http.Header,
	returnValues []*config.ReturnValue) (*httputil.CommResponse, error) {
	return w.RequestActivityWithOptions(ctx, act, params, headers, returnValues, ActivityRequestOptions{})
}

// RequestActivityWithOptions 同 RequestActivity，可通过 opts 控制返回值处理（如允许返回 nil）。
func (w *MQWorker) RequestActivityWithOptions(ctx context.Context, act *activity.Activity, params any, headers http.Header,
	returnValues []*config.ReturnValue, opts ActivityRequestOptions) (*httputil.CommResponse, error) {
	if act == nil {
		return nil, fmt.Errorf("activity is nil")
	}
	actNamespace := act.ActNamespace
	actName := act.ActName
	argTemplate := act.ArgTemplate

	if actNamespace == "" || actName == "" {
		return nil, fmt.Errorf("act_namespace and act_name are required")
	}
	ruleEngine := templates.NewRuleExprEngine()
	argAny, err := ruleEngine.RenderObject(argTemplate, params)
	if err != nil {
		return nil, err
	}
	resp, err := w.requestOneActivity(ctx, actNamespace, actName, argAny, headers)
	if err != nil {
		engine.MysqlLogErrorString("RequestActivity requestOneActivity", "argAny:", argAny, "argTemplate:", argTemplate, " params:", params,
			"headers:", headers, " returnValues:", returnValues, " activity:", act, "actNamespace:", actNamespace,
			" actName:", actName)
		return nil, err
	}

	actKey := fmt.Sprintf("%s/%s", act.ActNamespace, act.ActName)

	traceID := headers.Get(HeaderTraceIdKey)
	data, err := w.execActivityResponse(actKey, resp.Data, act.Responses, returnValues, traceID, opts.AllowNilReturn)
	if err != nil {
		engine.MysqlLogErrorString("RequestActivity execActivityResponse", "argAny:", argAny, "argTemplate:", argTemplate, " params:", params,
			"headers:", headers, " returnValues:", returnValues, " activity:", act, "actNamespace:", actNamespace,
			" actName:", actName)
		return nil, err
	}

	resp.Data = data
	return resp, nil
}

// rulegoxAlertSender 告警发送器抽象（与 commnode.AlertSender / workflow 共用同一契约）。
// 定义在 rulegox 包内，避免 rulegox -> commnode / workflow 的循环依赖：
// 真正的实现由 workflow 包在初始化时通过 SetAlertSender 注入。
// 与 commnode 不同，这里携带 project/env，便于按【环境变量级】告警配置（各自飞书群）发送，
// 而非统一的全局 webhook。
type rulegoxAlertSender interface {
	// SendAlertForEnv 向指定环境发送一条告警（实现侧应优先使用该环境的告警 webhook，
	// 未配置环境 webhook 时回落全局发送器；无全局发送器则静默 no-op）。
	SendAlertForEnv(ctx context.Context, project, env, title, content string)
}

// defaultRulegoxAlertSender 包级默认告警发送器（由 workflow 包注入）。
var defaultRulegoxAlertSender rulegoxAlertSender

// SetAlertSender 注入（或清空）rulegox 包级告警发送器。未注入时告警静默跳过。
func SetAlertSender(sender rulegoxAlertSender) {
	defaultRulegoxAlertSender = sender
}

// sendRulegoxAlert 在已注入告警发送器时异步发送告警，避免阻塞主流程；内部 recover 防异常影响业务。
func sendRulegoxAlert(project, env, title, content string) {
	if defaultRulegoxAlertSender == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("rulegox alert: panic when sending alert, title=%s, err=%v", title, r)
			}
		}()
		defaultRulegoxAlertSender.SendAlertForEnv(context.Background(), project, env, title, content)
	}()
}

// execActivityResponse 处理活动返回值
func (w *MQWorker) execActivityResponse(actKey string, respData any, respConfig map[string]any, returnValues []*config.ReturnValue, traceID string, allowNil bool) (any, error) {
	responses := ""
	if len(respConfig) > 0 {
		responses = conv.String(respConfig)
	}
	ruleEngine := templates.NewRuleExprEngine()
	data, err := ruleEngine.RenderObject(responses, respData)
	if err != nil {
		return nil, err
	}
	if len(returnValues) == 0 {
		return data, nil
	}
	// returnedNil 记录活动是否返回 nil，允许返回空时写入对象返回值的 _exists 字段
	returnedNil := data == nil
	if data == nil && allowNil {
		// 允许返回 nil：new 一个空对象（或按返回值类型的零值）替代 nil，后续按返回值定义补齐字段零值，
		// 下游可通过零值（如 user_id == 0）判断"无数据"。
		data = nilReturnPlaceholder(returnValues)
		log.Printf("mq_worker: activity %s returned nil, allow_nil_return=true, use placeholder %v, traceId=%s", actKey, data, traceID)
	}
	if data == nil {
		// 执行返回 nil 但 returnValues 有定义：活动执行成功却无返回值，按错误返回，
		// 避免下游引用该节点时拿到缺 key 而产生更难排查的逻辑错误；同时飞书告警提示运维。
		var rvList []string
		for _, rv := range returnValues {
			rvList = append(rvList, fmt.Sprintf("%s(%s)", rv.Key, rv.Type))
		}
		// 按【环境变量级】告警配置（各自飞书群）发送，回落全局 webhook；未配置则静默跳过。
		sendRulegoxAlert(w.Project, w.Env, "[工作流告警] 活动返回 nil",
			fmt.Sprintf("项目: %s\n环境: %s\n活动: %s\nTraceId: %s\n说明: 活动执行成功但返回值为 nil，下游引用该节点的参数/返回值需注意。\n返回值定义: %s\n时间: %s",
				w.Project, w.Env, actKey, traceID, strings.Join(rvList, ", "), time.Now().Format("2006-01-02 15:04:05")))
		return nil, fmt.Errorf("%s 该结果返回为nil，数据错误", actKey)
	}

	// 需要处理返回值的类型
	if cond.IsJsonObject(conv.String(data)) {
		var argMap map[string]any
		_ = conv.Unmarshal(data, &argMap)
		// 字段转换
		lo.ForEach(returnValues, func(returnValue *config.ReturnValue, index int) {
			var oneValue any
			if one, ok := lookupReturnPath(argMap, returnValue.Key); ok {
				oneValue = one
				if returnValue.Type != "" {
					one2, ok2 := conv.ConvertForTypeString(returnValue.Type, one)
					if ok2 {
						oneValue = one2
					}
				}
			} else {
				if returnValue.Type != "" {
					oneValue = conv.ZeroForTypeString(returnValue.Type)
				}
			}

			if returnValue.Name != "" {
				argMap[returnValue.Name] = oneValue
			} else {
				if returnValue.Key != "" {
					argMap[returnValue.Key] = oneValue
				}
			}
		})
		if allowNil {
			// 允许返回空的对象返回值附带 _exists：活动有返回为 true，返回 nil 用空对象代替时为 false，
			// 下游用 [responses._exists] 判断是否查到数据；活动自身返回的同名字段会被覆盖。
			if old, ok := argMap[NilReturnExistsKey]; ok {
				log.Printf("mq_worker: activity %s response field %s=%v overwritten, traceId=%s", actKey, NilReturnExistsKey, old, traceID)
			}
			argMap[NilReturnExistsKey] = !returnedNil
		}
		return argMap, nil
	} else {
		var newData = data //可能需要转换格式
		var argMap = make(map[string]any)
		for _, returnValue := range returnValues {
			if returnValue.Key == "" {
				var oneValue = data
				if returnValue.Type != "" {
					one2, ok2 := conv.ConvertForTypeString(returnValue.Type, data)
					if ok2 {
						oneValue = one2
						newData = one2
					}
				}
				if returnValue.Name != "" {
					argMap[returnValue.Name] = oneValue
				}
			}
		}
		if len(argMap) > 0 {
			return argMap, nil
		}
		return newData, nil
	}
}

// lookupReturnPath 按返回值 key 在活动返回对象中取值：先按完整 key 取（兼容 key 本身就含 "." 的平铺写法），
// 取不到再按 "." 分隔逐层向下查找嵌套对象，如 group_info.group_code、member.member_id。
func lookupReturnPath(m map[string]any, path string) (any, bool) {
	if v, ok := m[path]; ok {
		return v, true
	}
	if !strings.Contains(path, ".") {
		return nil, false
	}
	var cur any = m
	for _, part := range strings.Split(path, ".") {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = next[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// NilReturnExistsKey 允许返回空的活动，对象返回值里自动附带的「是否存在」字段名。
const NilReturnExistsKey = "_exists"

// nilReturnPlaceholder 允许返回 nil 时的替代值：
// 返回值定义中有具名 key（对象返回）时 new 一个空对象，由后续逻辑按类型补齐各字段零值；
// 只有整体返回（key 为空）时取其类型的零值，类型为空/未知/map 时同样 new 一个空对象，保证不返回 nil。
func nilReturnPlaceholder(returnValues []*config.ReturnValue) any {
	var scalarType string
	for _, rv := range returnValues {
		if rv == nil {
			continue
		}
		if rv.Key != "" {
			return map[string]any{}
		}
		if scalarType == "" {
			scalarType = rv.Type
		}
	}
	if zero := conv.ZeroForTypeString(scalarType); zero != nil {
		return zero
	}
	return map[string]any{}
}

// Stop 停止消费端，并清理心跳协程与 redis 连接。
func (w *MQWorker) Stop() {
	// 停止心跳上报
	w.hbMu.Lock()
	if w.hbStarted {
		w.hbStarted = false
		close(w.hbCancel)
	}
	if w.hbSoonTimer != nil {
		w.hbSoonTimer.Stop()
		w.hbSoonTimer = nil
	}
	w.hbMu.Unlock()
	// 最后再上报一次，确保服务端能看到最新状态
	w.reportHeartbeatOnce()

	if w.redisCli != nil {
		_ = w.redisCli.Close()
	}
	w.mqClient.Close()
}

// GetMQNamespace 返回 project+env 的 MQ 命名空间，格式为 workflow/<project>/<env>（导出供 commnode 组件上报 node 日志复用）。
func GetMQNamespace(projectName, env string) string {
	return fmt.Sprintf("%s/%s/%s", workflowTopic, projectName, env)
}
func getActivityTopic(actNamespace, actName string) string {
	return fmt.Sprintf("%s/%s/%s", activityTopic, actNamespace, actName)
}
