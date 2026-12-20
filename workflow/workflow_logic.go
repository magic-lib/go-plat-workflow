package workflow

import (
	"context"
	"fmt"
	"github.com/magic-lib/go-plat-retry/backoffretry"
	"github.com/magic-lib/go-plat-startupcfg/startupcfg"
	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/utils"
	"log"
	"time"
)

// WfConfig 工作流 worker
type WfConfig struct {
	ConfigKey   string `json:"config_key"`
	ProjectKey  string `json:"project_key"`
	EnvKey      string `json:"env_key"`
	ApiTokenKey string `json:"api_token_key"`
}

var defaultWorkflowLogic = &WfConfig{
	ConfigKey:   "workflow-server",
	ProjectKey:  "project",
	EnvKey:      "env",
	ApiTokenKey: "api-token",
}

type WfLogic struct {
	DomainName string `json:"domain_name"`
	Project    string `json:"project"`
	Env        string `json:"env"`
	ApiToken   string `json:"api_token"`
}

type RegActivityInfo struct {
	Namespace       string                  `json:"namespace"`
	ActivityName    string                  `json:"activity_name"`
	ActivityHandler utils.ContextAnyHandler `json:"activity_handler"`
}

func NewWorkflowLogic(svcCfg *startupcfg.ConfigAPI, wf *WfConfig) (*WfLogic, error) {
	if svcCfg == nil {
		return nil, fmt.Errorf("svcCfg is nil")
	}

	if wf == nil {
		wf = defaultWorkflowLogic
	} else {
		if wf.ConfigKey == "" {
			wf.ConfigKey = defaultWorkflowLogic.ConfigKey
		}
		if wf.ProjectKey == "" {
			wf.ProjectKey = defaultWorkflowLogic.ProjectKey
		}
		if wf.EnvKey == "" {
			wf.EnvKey = defaultWorkflowLogic.EnvKey
		}
		if wf.ApiTokenKey == "" {
			wf.ApiTokenKey = defaultWorkflowLogic.ApiTokenKey
		}
	}

	svcApi := svcCfg.ServiceAPI(wf.ConfigKey)
	if svcApi == nil {
		return nil, fmt.Errorf("ConfigKey not config: %s", wf.ConfigKey)
	}

	projectName, _ := svcApi.ConfigData(wf.ProjectKey)
	env, _ := svcApi.ConfigData(wf.EnvKey)
	apiToken, _ := svcApi.AuthData(wf.ApiTokenKey)
	projectNameStr := conv.String(projectName)
	envNameStr := conv.String(env)

	if projectNameStr == "" || envNameStr == "" || apiToken == "" {
		return nil, fmt.Errorf("project or env or apiToken is empty: config_key:%s project:%s, env:%s, apiToken:%s", wf.ConfigKey, projectNameStr, envNameStr, apiToken)
	}
	if svcApi.DomainName() == "" {
		return nil, fmt.Errorf("domainName is empty,config_key:%s", wf.ConfigKey)
	}

	return &WfLogic{
		DomainName: svcApi.DomainName(),
		Project:    projectNameStr,
		Env:        envNameStr,
		ApiToken:   apiToken,
	}, nil
}

func (l *WfLogic) getWfWorker(ctx context.Context) (*WfWorker, error) {
	return NewWfWorkerFromRedisConfigAPI(ctx, l.Project, l.Env, l.DomainName, l.ApiToken)
}

// InvokeWorkerFlowAPI 调用 workflow 活动 API
func (l *WfLogic) InvokeWorkerFlowAPI(ctx context.Context, invokeReq *InvokeRequest) (any, error) {
	if invokeReq == nil {
		return nil, fmt.Errorf("invokeReq is nil")
	}
	if invokeReq.ChainKey == "" {
		return nil, fmt.Errorf("chain_key is empty")
	}
	if invokeReq.Payload == nil {
		invokeReq.Payload = make(map[string]any)
	}

	data, err := InvokeWorkerFlowAPI(ctx, l.Project, l.Env, l.DomainName, l.ApiToken, invokeReq)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// 注册 activity 失败后的重试间隔：从 1 秒开始翻倍，最长 10 秒一次。
// 不传间隔时 backoffretry 默认最长 1 小时一次，客户端先于 workflow 平台启动时，连续失败几次后
// 要等好几分钟才重试，导致重启后很久 activity 才全部注册上线。
const (
	registerRetryInitialDelay = time.Second
	registerRetryMaxDelay     = 10 * time.Second
)

// activitySubscriber 注册 activity 所需的 worker 能力（WfWorker 实现），便于单测替换。
type activitySubscriber interface {
	SubscribeActivity(actNamespace, actName string, handler utils.ContextAnyHandler) error
	Start() error
}

// activityRegistrar 一次 RegisterActivities 的注册状态：worker 只创建一次，重试时只重新订阅失败的 activity，
// 不再每次重试都新建 worker、把全部 activity 重订阅一遍（旧 worker 的连接和心跳协程会泄漏）。
// backoffretry 串行调用 run，无并发。
type activityRegistrar struct {
	getWorker func(ctx context.Context) (activitySubscriber, error)
	worker    activitySubscriber
	pending   []*RegActivityInfo
}

func newActivityRegistrar(getWorker func(ctx context.Context) (activitySubscriber, error), allActivities []*RegActivityInfo) *activityRegistrar {
	r := &activityRegistrar{getWorker: getWorker}
	seen := make(map[string]struct{}, len(allActivities))
	for _, m := range allActivities {
		if m == nil {
			continue
		}
		if m.ActivityHandler == nil {
			// 没有处理函数重试也不会成功，只记日志不进入重试
			log.Println("RegisterActivities skip: ActivityHandler is nil:", m.Namespace, "/", m.ActivityName)
			continue
		}
		key := m.Namespace + "|" + m.ActivityName
		if _, ok := seen[key]; ok {
			// 重复注册同一个 activity 会一直报 topic already start，去重后不进入重试
			log.Println("RegisterActivities skip duplicate:", m.Namespace, "/", m.ActivityName)
			continue
		}
		seen[key] = struct{}{}
		r.pending = append(r.pending, m)
	}
	return r
}

func (r *activityRegistrar) run(ctx context.Context) error {
	if r.worker == nil {
		w, err := r.getWorker(ctx)
		if err != nil {
			log.Println("RegisterActivities err:", err)
			return err
		}
		if w == nil {
			return fmt.Errorf("RegisterActivities: worker is nil")
		}
		r.worker = w
	}
	if len(r.pending) == 0 {
		return nil
	}
	var (
		failed     []*RegActivityInfo
		regErrs    []error
		subscribed int
	)
	for _, m := range r.pending {
		if e := r.worker.SubscribeActivity(m.Namespace, m.ActivityName, m.ActivityHandler); e != nil {
			log.Println("RegisterActivities failed namespace:", m.Namespace, " name:", m.ActivityName, " error:", e)
			failed = append(failed, m)
			regErrs = append(regErrs, e)
			continue
		}
		subscribed++
	}
	// 本轮有新订阅成功的 activity 才（重新）启动消费端 server：每个 activity 是独立的 asynq 队列，
	// 必须在订阅完成、队列集合确定后启动才能消费到。
	if subscribed > 0 {
		if startErr := r.worker.Start(); startErr != nil {
			log.Println("RegisterActivities start server error:", startErr)
			return startErr
		}
	}
	r.pending = failed
	if len(failed) > 0 {
		return fmt.Errorf("some activities failed to register (%d): %v", len(failed), regErrs)
	}
	return nil
}

func (l *WfLogic) RegisterActivities(ctx context.Context, allActivities []*RegActivityInfo) error {
	r := newActivityRegistrar(func(ctx context.Context) (activitySubscriber, error) {
		w, err := l.getWfWorker(ctx)
		if err != nil || w == nil {
			return nil, err
		}
		return w, nil
	}, allActivities)
	return backoffretry.AsyncBackoffRetry(ctx, func() error {
		return r.run(ctx)
	}, registerRetryInitialDelay, registerRetryMaxDelay)
}

func (l *WfLogic) RegisterNamespaceActivities(ctx context.Context, activityNamespace string, actionMap map[string]utils.ContextAnyHandler) error {
	if len(actionMap) == 0 {
		return nil
	}
	allMethodList := make([]*RegActivityInfo, 0)
	for k, v := range actionMap {
		allMethodList = append(allMethodList, &RegActivityInfo{
			Namespace:       activityNamespace,
			ActivityName:    k,
			ActivityHandler: v,
		})
	}
	return l.RegisterActivities(ctx, allMethodList)
}
