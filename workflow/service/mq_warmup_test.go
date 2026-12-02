package service

import (
	"context"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

func TestWarmupEnvMQWorkers(t *testing.T) {
	envs := []*workflow.EnvConfigDef{
		{Project: "p1", EnvName: "test", RedisConfig: &workflow.RedisConfig{Addr: "127.0.0.1:6379"}},
		{Project: "p1", EnvName: "prod", RedisConfig: &workflow.RedisConfig{Addr: "10.0.0.1:6379"}},
		{Project: "p2", EnvName: "dev", RedisConfig: &workflow.RedisConfig{Addr: "  "}}, // 未配置地址，跳过
		{Project: "p3", EnvName: "dev"}, // 没有 Redis 配置，跳过
		nil,
	}
	var mu sync.Mutex
	var called []string
	ok, total := warmupEnvMQWorkers(context.Background(), envs, func(ctx context.Context, project, envName string) error {
		mu.Lock()
		called = append(called, project+"|"+envName)
		mu.Unlock()
		if envName == "prod" {
			return errors.New("dial timeout") // 单个环境失败不影响其他环境
		}
		return nil
	})
	sort.Strings(called)
	if total != 2 || ok != 1 {
		t.Fatalf("ok=%d total=%d, want ok=1 total=2", ok, total)
	}
	if len(called) != 2 || called[0] != "p1|prod" || called[1] != "p1|test" {
		t.Fatalf("called = %v", called)
	}
}

func TestWarmupEnvMQWorkersConcurrencyLimit(t *testing.T) {
	envs := make([]*workflow.EnvConfigDef, 0, 10)
	for i := 0; i < 10; i++ {
		envs = append(envs, &workflow.EnvConfigDef{Project: "p", EnvName: string(rune('a' + i)), RedisConfig: &workflow.RedisConfig{Addr: "127.0.0.1:6379"}})
	}
	var running, maxRunning atomic.Int64
	ok, total := warmupEnvMQWorkers(context.Background(), envs, func(ctx context.Context, project, envName string) error {
		n := running.Add(1)
		for {
			m := maxRunning.Load()
			if n <= m || maxRunning.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		return nil
	})
	if ok != 10 || total != 10 {
		t.Fatalf("ok=%d total=%d", ok, total)
	}
	if maxRunning.Load() > mqWarmupConcurrency {
		t.Fatalf("max concurrent warmups = %d, limit %d", maxRunning.Load(), mqWarmupConcurrency)
	}
}

func TestShouldLogMQWarmupFailure(t *testing.T) {
	key := "p|env-log-" + time.Now().Format("150405.000000")
	defer mqWarmupFailLogAt.Delete(key)
	now := time.Now()
	if !shouldLogMQWarmupFailure(key, now) {
		t.Fatalf("first failure should be logged")
	}
	if shouldLogMQWarmupFailure(key, now.Add(time.Minute)) {
		t.Fatalf("repeated failure within interval should not be logged")
	}
	if !shouldLogMQWarmupFailure(key, now.Add(mqWarmupFailLogInterval+time.Second)) {
		t.Fatalf("failure after interval should be logged again")
	}
}
