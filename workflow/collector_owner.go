package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"
)

// 日志收集权：同一个 Redis 库只允许一个归属方（写入同一个数据库的服务）消费日志。
// worker 上报的 activity / node 日志是 Redis list，收集器 LPOP 取走即删；
// 如果两套服务（如正式服和测试服）配置了同一个 Redis，会互相抢日志，抢走的写进对方的库，本方就查不到。
// 因此收集器连上 Redis 后先抢占收集权：抢到的才消费日志；被别的归属方占着时只跳过日志消费并告警，
// 心跳扫描是只读的，不受影响。
const (
	// collectorOwnerKey 收集权锁 key（每个 Redis 库一把），value 为归属方 ID
	collectorOwnerKey = "workflow:collector:owner"
	// collectorOwnerTTL 收集权有效期：归属方停止续期（下线）后，最多这么久其它归属方可接管
	collectorOwnerTTL = 60 * time.Second
	// collectorOwnerRenewInterval 续期 / 重试抢占的间隔，需明显小于 collectorOwnerTTL
	collectorOwnerRenewInterval = 20 * time.Second
	// collectorConflictAlertInterval 收集权冲突持续期间，重复告警的间隔
	collectorConflictAlertInterval = time.Hour
)

// collectorOwnerAcquireScript 抢占或续期收集权：无人持有则占上；本方持有则续期；返回当前持有者。
var collectorOwnerAcquireScript = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if not v then
  redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
  return ARGV[1]
end
if v == ARGV[1] then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return v
`)

// collectorOwnerReleaseScript 释放收集权：仅当仍由本方持有时删除，避免误删别人的。
var collectorOwnerReleaseScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
`)

// SetOwner 设置收集器的归属方 ID（需在 Start 前调用）。
// 同一归属方的多个副本写入同一个数据库，应使用相同的 ID（可共同消费）；不同数据库的服务 ID 必须不同。
// 为空时不做收集权控制（与旧版本行为一致）。
func (c *ActivityCollector) SetOwner(ownerID string) {
	c.ownerID = strings.TrimSpace(ownerID)
}

// acquireCollectorOwner 抢占或续期收集权，返回是否由本方持有以及当前持有者。
func acquireCollectorOwner(ctx context.Context, cli *redis.Client, ownerID string) (bool, string, error) {
	cur, err := collectorOwnerAcquireScript.Run(ctx, cli, []string{collectorOwnerKey},
		ownerID, collectorOwnerTTL.Milliseconds()).Text()
	if err != nil {
		return false, "", fmt.Errorf("acquire collector owner: %w", err)
	}
	return cur == ownerID, cur, nil
}

// releaseCollectorOwner 释放本方持有的收集权（服务停止或任务关闭时调用，便于其它归属方尽快接管）。
func releaseCollectorOwner(ctx context.Context, cli *redis.Client, ownerID string) error {
	if err := collectorOwnerReleaseScript.Run(ctx, cli, []string{collectorOwnerKey}, ownerID).Err(); err != nil {
		return fmt.Errorf("release collector owner: %w", err)
	}
	return nil
}

// refreshOwner 抢占或续期该任务的收集权，并在状态变化时记日志、冲突时告警。
// 环境配置关闭了日志收集时不消费、并释放本方持有的收集权（让该收的一方接管）；
// 未设置归属方 ID 时只看开关。
func (c *ActivityCollector) refreshOwner(t *redisTask) {
	t.ownerMu.Lock()
	defer t.ownerMu.Unlock()
	if !t.collectEnabled.Load() {
		if t.owned.Swap(false) && c.ownerID != "" {
			if err := releaseCollectorOwner(context.Background(), t.redisCli, c.ownerID); err != nil {
				log.Warn().Err(err).Str("project", t.project).Str("env", t.env).Msg("activity collector: release owner failed")
			}
		}
		t.conflictOwner = ""
		t.lastConflictAlert = time.Time{}
		return
	}
	if c.ownerID == "" {
		t.owned.Store(true)
		return
	}
	owned, cur, err := acquireCollectorOwner(context.Background(), t.redisCli, c.ownerID)
	if err != nil {
		// Redis 暂时不可用：保持原状态，下一轮再试（不可用时日志本来也取不到）
		log.Warn().Err(err).Str("project", t.project).Str("env", t.env).Msg("activity collector: refresh owner failed")
		return
	}
	wasOwned := t.owned.Swap(owned)
	if owned {
		if !wasOwned && t.conflictOwner != "" {
			log.Info().Str("project", t.project).Str("env", t.env).Str("previous_owner", t.conflictOwner).
				Msg("activity collector: collect owner acquired, start consuming logs")
		}
		t.conflictOwner = ""
		t.lastConflictAlert = time.Time{}
		return
	}
	now := time.Now()
	changed := cur != t.conflictOwner
	t.conflictOwner = cur
	if !changed && now.Sub(t.lastConflictAlert) < collectorConflictAlertInterval {
		return
	}
	t.lastConflictAlert = now
	log.Error().Str("project", t.project).Str("env", t.env).Str("redis", t.redisAddr).
		Str("owner", cur).Str("self", c.ownerID).
		Msg("activity collector: redis logs are collected by another service, skip consuming logs")
	sendCollectorConflictAlert(t.project, t.env, collectorConflictAlertContent(t.project, t.env, t.redisAddr, cur, c.ownerID, now))
}

// collectorConflictAlertContent 收集权冲突告警内容。
func collectorConflictAlertContent(project, env, redisAddr, owner, self string, now time.Time) string {
	return strings.Join([]string{
		"项目: " + project,
		"环境: " + env,
		"Redis: " + redisAddr,
		"当前收集方: " + owner,
		"本服务: " + self,
		"说明: 该 Redis 的 activity/node 日志已由其它服务（写入其它数据库）收集，本服务跳过日志消费，避免互相抢日志。" +
			"请检查两边的环境配置，删除不该指向这个 Redis 的那一条；对方下线 1 分钟后本服务会自动接管。",
		"时间: " + now.Format("2006-01-02 15:04:05"),
	}, "\n")
}

// sendCollectorConflictAlert 按环境告警配置发送收集权冲突告警（未开启告警的环境不发）。
func sendCollectorConflictAlert(project, env, content string) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Msgf("activity collector: panic when sending conflict alert, err=%v", r)
			}
		}()
		envAwareAlertSender{}.SendAlertForEnv(context.Background(), project, env,
			"[工作流告警] 日志收集冲突：Redis 已被其它服务收集", content)
	}()
}

// ownerLoop 周期续期 / 重试抢占收集权。
func (c *ActivityCollector) ownerLoop(t *redisTask) {
	ticker := time.NewTicker(collectorOwnerRenewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-t.stopCh:
			return
		case <-ticker.C:
			c.refreshOwner(t)
		}
	}
}
