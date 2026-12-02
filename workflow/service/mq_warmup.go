package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox/components/commnode"
)

// MQ worker 预热：进程启动后首次调用 Activity 需现场连接 Redis、建立结果订阅，
// 跨地域访问 Redis 时会多出数秒（见 trace caf292b8-ee79-11f1-b848-d2b65a85ad45）。
// 启动及环境配置变更后异步预热，并定时保活，把建连开销挪到业务调用之前。
const (
	// mqWarmupConcurrency 启动预热时同时预热的环境数
	mqWarmupConcurrency = 4
	// mqWarmupTimeout 单个环境预热的超时时间
	mqWarmupTimeout = 10 * time.Second
	// MQKeepaliveInterval 已缓存 worker 的保活间隔，需小于 go-redis 空闲连接回收时间（默认 30 分钟）
	MQKeepaliveInterval = 5 * time.Minute
	// mqWarmupFailLogInterval 同一环境预热/保活失败的日志间隔，避免连不上的环境每次保活都刷日志
	mqWarmupFailLogInterval = 30 * time.Minute
)

// mqWarmupFailLogAt 各环境（project|env）最近一次记录预热失败日志的时间
var mqWarmupFailLogAt sync.Map

// WarmupMQWorkers 预热全部环境的 MQ worker，未配置 Redis 的环境跳过；单个环境失败只记日志，不影响其他环境。
func (s *WorkflowService) WarmupMQWorkers(ctx context.Context) {
	envs, err := s.ListAllEnvConfigs(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("mq warmup: list env configs failed")
		return
	}
	start := time.Now()
	ok, total := warmupEnvMQWorkers(ctx, envs, s.WarmupEnvMQWorker)
	log.Info().Int("ok", ok).Int("total", total).Dur("cost", time.Since(start)).Msg("mq warmup finished")
}

// WarmupEnvMQWorker 预热单个环境的 MQ worker。Redis 连接按执行时同样的方式解析（GetRedisConnect），
// 保证与执行时的 worker 缓存键一致。
func (s *WorkflowService) WarmupEnvMQWorker(ctx context.Context, project, envName string) error {
	ctx, cancel := context.WithTimeout(ctx, mqWarmupTimeout)
	defer cancel()
	redisCfg, err := s.GetRedisConnect(ctx, project, envName)
	if err != nil {
		err = fmt.Errorf("resolve redis config: %w", err)
		logMQWarmupFailure(project, envName, err, time.Now())
		return err
	}
	start := time.Now()
	if err := commnode.WarmupMQWorker(ctx, project, envName, redisCfg); err != nil {
		logMQWarmupFailure(project, envName, err, time.Now())
		return err
	}
	mqWarmupFailLogAt.Delete(mqWarmupKey(project, envName))
	log.Info().Str("project", project).Str("env_name", envName).Dur("cost", time.Since(start)).Msg("mq worker warmed up")
	return nil
}

// KeepaliveMQWorkers 对已缓存的 MQ worker 保活一次（Ping），失败按环境限频记日志。
func (s *WorkflowService) KeepaliveMQWorkers(ctx context.Context) {
	for _, r := range commnode.KeepaliveMQWorkers(ctx) {
		if r.Err != nil {
			logMQWarmupFailure(r.Project, r.Env, r.Err, time.Now())
			continue
		}
		mqWarmupFailLogAt.Delete(mqWarmupKey(r.Project, r.Env))
	}
}

// warmupEnvMQWorkers 并发（最多 mqWarmupConcurrency 个）预热已配置 Redis 的环境，返回成功数与需预热的环境数。
func warmupEnvMQWorkers(ctx context.Context, envs []*workflow.EnvConfigDef,
	warmOne func(ctx context.Context, project, envName string) error) (ok, total int) {
	var okCount atomic.Int64
	var wg sync.WaitGroup
	sem := make(chan struct{}, mqWarmupConcurrency)
	for _, e := range envs {
		if e == nil || e.RedisConfig == nil || strings.TrimSpace(e.RedisConfig.Addr) == "" {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		total++
		wg.Add(1)
		sem <- struct{}{}
		go func(project, envName string) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					log.Error().Str("project", project).Str("env_name", envName).Msgf("mq warmup panic recovered: %v", r)
				}
			}()
			if warmOne(ctx, project, envName) == nil {
				okCount.Add(1)
			}
		}(e.Project, e.EnvName)
	}
	wg.Wait()
	return int(okCount.Load()), total
}

func mqWarmupKey(project, envName string) string {
	return project + "|" + envName
}

// logMQWarmupFailure 记录预热/保活失败；同一环境 mqWarmupFailLogInterval 内只记一次。
func logMQWarmupFailure(project, envName string, err error, now time.Time) {
	if !shouldLogMQWarmupFailure(mqWarmupKey(project, envName), now) {
		return
	}
	log.Warn().Err(err).Str("project", project).Str("env_name", envName).Msg("mq worker warmup failed")
}

func shouldLogMQWarmupFailure(key string, now time.Time) bool {
	if v, ok := mqWarmupFailLogAt.Load(key); ok {
		if last, _ := v.(time.Time); now.Sub(last) < mqWarmupFailLogInterval {
			return false
		}
	}
	mqWarmupFailLogAt.Store(key, now)
	return true
}
