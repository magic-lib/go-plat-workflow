package service

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/id-generator/id"
	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/rulego/rulego/api/types"
)

func waitCtx(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// 提交后立即返回；达到并发上限时拒绝，有流程结束后可再次提交。
func TestBackgroundFlowsLimit(t *testing.T) {
	b := newBackgroundFlows(1)
	release := make(chan struct{})
	begin := time.Now()
	if err := b.Go(func() { <-release }); err != nil {
		t.Fatal(err)
	}
	if time.Since(begin) > time.Second {
		t.Fatal("提交后台流程应立即返回")
	}
	if err := b.Go(func() { t.Error("超出上限的流程不应执行") }); !errors.Is(err, ErrBackgroundFlowBusy) {
		t.Fatalf("期望 ErrBackgroundFlowBusy，实际 %v", err)
	}
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := b.Go(func() {})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("流程结束后应能再次提交: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := b.CloseAndWait(waitCtx(t, 3*time.Second)); err != nil {
		t.Fatal(err)
	}
}

// 停机时等待已接收的流程执行完，且不再接收新流程。
func TestBackgroundFlowsCloseAndWait(t *testing.T) {
	b := newBackgroundFlows(10)
	var finished atomic.Int32
	for i := 0; i < 3; i++ {
		if err := b.Go(func() {
			time.Sleep(100 * time.Millisecond)
			finished.Add(1)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.CloseAndWait(waitCtx(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if finished.Load() != 3 {
		t.Fatalf("应等待 3 个流程执行完，实际 %d", finished.Load())
	}
	if err := b.Go(func() {}); !errors.Is(err, ErrBackgroundFlowClosed) {
		t.Fatalf("期望 ErrBackgroundFlowClosed，实际 %v", err)
	}
}

// 超过截止时间仍未执行完时返回错误，不会一直阻塞停机。
func TestBackgroundFlowsCloseTimeout(t *testing.T) {
	b := newBackgroundFlows(10)
	release := make(chan struct{})
	defer close(release)
	if err := b.Go(func() { <-release }); err != nil {
		t.Fatal(err)
	}
	err := b.CloseAndWait(waitCtx(t, 50*time.Millisecond))
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "1 个") {
		t.Fatalf("期望超时错误并带未完成数量，实际 %v", err)
	}
}

// panic 不影响服务，名额会释放，并作为错误通知一次。
func TestBackgroundFlowPanic(t *testing.T) {
	b := newBackgroundFlows(1)
	var calls int
	var got error
	if err := b.Go(func() {
		runFlowAndNotify(func() (any, error) { panic("boom") }, func(_ any, err error) {
			calls++
			got = err
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.CloseAndWait(waitCtx(t, 3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || got == nil || !strings.Contains(got.Error(), "boom") {
		t.Fatalf("panic 应通知一次错误: calls=%d err=%v", calls, got)
	}

	// 通知回调自身 panic 也不能让进程退出
	b = newBackgroundFlows(1)
	if err := b.Go(func() { panic("callback") }); err != nil {
		t.Fatal(err)
	}
	if err := b.CloseAndWait(waitCtx(t, 3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if b.running != 0 {
		t.Fatalf("panic 后应释放名额，running=%d", b.running)
	}
}

// 缺少入参时当场返回错误，流程不在后台执行。
func TestInvokeRootChainNoWaitMissingArgument(t *testing.T) {
	s := &WorkflowService{
		invokeRootChainMapCache: cmap.New[*invokeCacheEntry](),
		invokeCacheGen:          map[string]uint64{},
		chainPoolVersions:       cmap.New[*chainPoolEntry](),
		bgFlows:                 newBackgroundFlows(1),
	}
	rc := &types.RuleChain{}
	rc.RuleChain.ID = "R1"
	rc.Metadata.Nodes = []*types.RuleNode{{
		Id:   "N1",
		Type: "custom/Activity",
		Configuration: types.Configuration{"arguments": []any{
			map[string]any{"key": "audit_order_id", "type": "int64", "value": "{{arguments.audit_order_id}}", "policy": "backend"},
		}},
	}}
	s.invokeRootChainMapCache.Set(id.GetUUID("p-key"), &invokeCacheEntry{
		RuleChain: rc, ReleaseID: "R1@1", Version: "1", CachedAt: time.Now(),
	})
	err := s.InvokeRootChainNoWait(context.Background(), "p", "key", "test", "t1", map[string]any{}, func(any, error) {
		t.Error("检查未通过时不应执行流程")
	})
	if err == nil || !strings.Contains(err.Error(), "audit_order_id") {
		t.Fatalf("缺少入参应当场返回错误，实际 %v", err)
	}
	if err := s.WaitBackgroundFlows(waitCtx(t, time.Second)); err != nil {
		t.Fatal(err)
	}
}

// 拆分后，发布版本标识和引擎池 key 仍按发布版本生成。
func TestResolvePublishedRootChainFromCache(t *testing.T) {
	s := &WorkflowService{
		invokeRootChainMapCache: cmap.New[*invokeCacheEntry](),
		invokeCacheGen:          map[string]uint64{},
		chainPoolVersions:       cmap.New[*chainPoolEntry](),
	}
	key := id.GetUUID("p-key")
	rc := &types.RuleChain{}
	s.invokeRootChainMapCache.Set(key, &invokeCacheEntry{RuleChain: rc, ReleaseID: "R1@3", Version: "3", PublishedAt: time.UnixMilli(1000), CachedAt: time.Now()})
	got, cfg, err := s.resolvePublishedRootChain(context.Background(), "p", "key")
	if err != nil {
		t.Fatal(err)
	}
	if got != rc || !cfg.UseCache || !strings.HasPrefix(cfg.PoolKey, key+"@3@") || cfg.RootChainReleaseID != "R1@3" || cfg.IsAsync {
		t.Fatalf("执行配置不符: %+v", cfg)
	}
	oldKey := cfg.PoolKey
	if _, cfg, err = s.resolvePublishedRootChain(context.Background(), "p", "key"); err != nil || cfg.PoolKey != oldKey {
		t.Fatalf("内容没改过时应沿用同一个引擎池 key: %+v %v", cfg, err)
	}

	// 同一版本内容改过（发布时间变了）：引擎池 key 必须变，否则再设为生效会继续跑旧内容
	s.invokeRootChainMapCache.Set(key, &invokeCacheEntry{RuleChain: rc, ReleaseID: "R1@3", Version: "3", PublishedAt: time.UnixMilli(2000), CachedAt: time.Now()})
	_, cfg, err = s.resolvePublishedRootChain(context.Background(), "p", "key")
	if err != nil || cfg.PoolKey == oldKey || !strings.HasPrefix(cfg.PoolKey, key+"@3@") {
		t.Fatalf("修改后引擎池 key 应变化: %+v %v", cfg, err)
	}
	if e, _ := s.chainPoolVersions.Get(key); len(e.versions) != 1 || e.versions["3"].PoolKey != cfg.PoolKey {
		t.Fatalf("登记表应只保留新 key: %+v", e.versions)
	}
}

func TestClonePayloadIndependent(t *testing.T) {
	src := map[string]any{"a": map[string]any{"b": "1"}}
	dst, err := clonePayload(src)
	if err != nil {
		t.Fatal(err)
	}
	dst["a"].(map[string]any)["b"] = "2"
	if src["a"].(map[string]any)["b"] != "1" {
		t.Fatal("修改副本不应影响原入参")
	}
}
