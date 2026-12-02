package commnode

import (
	"context"
	"testing"

	"github.com/magic-lib/go-plat-utils/conn"
)

// TestWarmupMQWorker 验证预热按执行同样的缓存键创建 worker（执行时只查缓存即可命中），保活能遍历到已缓存 worker。
// 依赖本机 127.0.0.1:6379 的 Redis，不可用时跳过。
func TestWarmupMQWorker(t *testing.T) {
	redisCfg := &conn.Connect{Driver: "redis", Host: "127.0.0.1", Port: "6379", Database: "0"}
	project, env := "warmup-test", "unit"
	defer CloseAllMQWorkers()

	if err := WarmupMQWorker(context.Background(), project, env, redisCfg); err != nil {
		t.Skipf("redis not available, skip: %v", err)
	}
	// 执行时用相同配置查缓存（factory 为 nil 只查不建），应命中预热建好的 worker
	cached, err := GetMQWorker(project, env, &conn.Connect{Driver: "redis", Host: "127.0.0.1", Port: "6379", Database: "0"}, nil)
	if err != nil || cached == nil {
		t.Fatalf("warmed worker should be cached for execution: %v", err)
	}
	// 重复预热复用同一个 worker
	if err := WarmupMQWorker(context.Background(), project, env, redisCfg); err != nil {
		t.Fatalf("repeated warmup error: %v", err)
	}
	again, _ := GetMQWorker(project, env, redisCfg, nil)
	if again != cached {
		t.Fatalf("repeated warmup should reuse the cached worker")
	}

	found := false
	for _, r := range KeepaliveMQWorkers(context.Background()) {
		if r.Project == project && r.Env == env {
			found = true
			if r.Err != nil {
				t.Fatalf("keepalive error: %v", r.Err)
			}
		}
	}
	if !found {
		t.Fatalf("keepalive should cover the warmed worker")
	}
}
