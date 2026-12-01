package workflow

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// startTestRedis 在随机端口启动一个临时 redis-server（不落盘），本机没有 redis-server 时跳过。
func startTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	bin, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("redis-server not found, skip")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	cmd := exec.Command(bin, "--port", fmt.Sprint(port), "--bind", "127.0.0.1", "--save", "", "--appendonly", "no")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start redis-server: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	cli := redis.NewClient(&redis.Options{Addr: fmt.Sprintf("127.0.0.1:%d", port)})
	t.Cleanup(func() { _ = cli.Close() })
	for i := 0; i < 50; i++ {
		if cli.Ping(context.Background()).Err() == nil {
			return cli
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("redis-server not ready")
	return nil
}

func TestAcquireReleaseCollectorOwner(t *testing.T) {
	cli := startTestRedis(t)
	ctx := context.Background()

	owned, cur, err := acquireCollectorOwner(ctx, cli, "prod-db")
	if err != nil || !owned || cur != "prod-db" {
		t.Fatalf("first acquire: owned=%v cur=%q err=%v", owned, cur, err)
	}
	// 本方续期：仍持有，TTL 被刷新
	if owned, _, _ = acquireCollectorOwner(ctx, cli, "prod-db"); !owned {
		t.Fatal("renew by same owner should keep owned")
	}
	if ttl := cli.PTTL(ctx, collectorOwnerKey).Val(); ttl <= 0 || ttl > collectorOwnerTTL {
		t.Fatalf("unexpected ttl %v", ttl)
	}
	// 其它归属方抢不到，且拿到当前持有者
	owned, cur, err = acquireCollectorOwner(ctx, cli, "test-db")
	if err != nil || owned || cur != "prod-db" {
		t.Fatalf("other owner: owned=%v cur=%q err=%v", owned, cur, err)
	}
	// 非持有者释放不生效
	if err := releaseCollectorOwner(ctx, cli, "test-db"); err != nil {
		t.Fatal(err)
	}
	if v := cli.Get(ctx, collectorOwnerKey).Val(); v != "prod-db" {
		t.Fatalf("release by non-owner deleted lock, value=%q", v)
	}
	// 持有者释放后，其它归属方可接管
	if err := releaseCollectorOwner(ctx, cli, "prod-db"); err != nil {
		t.Fatal(err)
	}
	if owned, _, _ = acquireCollectorOwner(ctx, cli, "test-db"); !owned {
		t.Fatal("other owner should acquire after release")
	}
}

type memActivityLogStore struct {
	mu   sync.Mutex
	logs []*ActivityLogDef
}

func (m *memActivityLogStore) Create(_ context.Context, def *ActivityLogDef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logs = append(m.logs, def)
	return nil
}

func (m *memActivityLogStore) ListByActivity(context.Context, string, string, *ActivityLogFilter) ([]*ActivityLogDef, int64, error) {
	return nil, 0, nil
}

func (m *memActivityLogStore) DeleteByActivity(context.Context, string, string) error { return nil }

func (m *memActivityLogStore) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.logs)
}

// 收集权被其它服务占用时不消费日志；对方释放后本方接管并开始消费。
func TestCollectLogsLoopRespectsOwner(t *testing.T) {
	cli := startTestRedis(t)
	ctx := context.Background()
	if err := cli.Set(ctx, collectorOwnerKey, "prod-db", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	logKey := collectorLogPrefix + "yangloan:test"
	if err := cli.RPush(ctx, logKey, `{"project":"yangloan","env":"test","act_name":"A","trace_id":"t1"}`).Err(); err != nil {
		t.Fatal(err)
	}

	store := &memActivityLogStore{}
	c := NewActivityCollector(store, nil, nil)
	c.SetOwner("test-db")
	task := &redisTask{project: "yangloan", env: "test", redisCli: cli, redisAddr: "127.0.0.1/0", stopCh: make(chan struct{})}
	task.collectEnabled.Store(true)
	c.refreshOwner(task)
	if task.owned.Load() {
		t.Fatal("should not own while another owner holds the lock")
	}
	if task.conflictOwner != "prod-db" {
		t.Fatalf("conflictOwner = %q", task.conflictOwner)
	}

	done := make(chan struct{})
	go func() { c.collectLogsLoop(task); close(done) }()
	defer func() { close(task.stopCh); <-done }()

	time.Sleep(1500 * time.Millisecond)
	if n := cli.LLen(ctx, logKey).Val(); n != 1 || store.count() != 0 {
		t.Fatalf("logs consumed without owner: llen=%d saved=%d", n, store.count())
	}

	// 对方下线释放 → 本方接管并消费
	if err := releaseCollectorOwner(ctx, cli, "prod-db"); err != nil {
		t.Fatal(err)
	}
	c.refreshOwner(task)
	if !task.owned.Load() || task.conflictOwner != "" {
		t.Fatalf("should own after release: owned=%v conflict=%q", task.owned.Load(), task.conflictOwner)
	}
	deadline := time.Now().Add(5 * time.Second)
	for store.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if store.count() != 1 {
		t.Fatalf("saved = %d, want 1", store.count())
	}
}

// 未设置归属方 ID 时不做控制（兼容旧行为），也不会写锁。
func TestRefreshOwnerWithoutOwnerID(t *testing.T) {
	cli := startTestRedis(t)
	c := NewActivityCollector(&memActivityLogStore{}, nil, nil)
	task := &redisTask{redisCli: cli, stopCh: make(chan struct{})}
	task.collectEnabled.Store(true)
	c.refreshOwner(task)
	if !task.owned.Load() {
		t.Fatal("empty owner id should always own")
	}
	if n := cli.Exists(context.Background(), collectorOwnerKey).Val(); n != 0 {
		t.Fatal("lock should not be written without owner id")
	}
}

func TestCollectorConflictAlertContent(t *testing.T) {
	got := collectorConflictAlertContent("yangloan", "test", "122.8.134.198:6379/4", "prod:3306/workflow#aaaa", "test:3306/workflow#bbbb",
		time.Date(2026, 12, 1, 15, 0, 0, 0, time.Local))
	for _, want := range []string{"项目: yangloan", "环境: test", "Redis: 122.8.134.198:6379/4",
		"当前收集方: prod:3306/workflow#aaaa", "本服务: test:3306/workflow#bbbb", "时间: 2026-12-01 15:00:00"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

type staticEnvLister struct {
	mu   sync.Mutex
	envs []*EnvConfigDef
}

func (l *staticEnvLister) ListAllEnvConfigs(context.Context) ([]*EnvConfigDef, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.envs, nil
}

func (l *staticEnvLister) set(disabled bool, addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.envs = []*EnvConfigDef{{Project: "yangloan", EnvName: "test",
		RedisConfig: &RedisConfig{Addr: addr, LogCollectDisabled: disabled}}}
}

// 日志收集开关：关闭时不消费也不占收集权；打开后立即抢占并消费；再关闭立即释放收集权。
func TestReconcileLogCollectSwitch(t *testing.T) {
	cli := startTestRedis(t)
	ctx := context.Background()
	addr := cli.Options().Addr
	logKey := collectorLogPrefix + "yangloan:test"
	if err := cli.RPush(ctx, logKey, `{"project":"yangloan","env":"test","act_name":"A","trace_id":"t1"}`).Err(); err != nil {
		t.Fatal(err)
	}

	store := &memActivityLogStore{}
	lister := &staticEnvLister{}
	lister.set(true, addr)
	c := NewActivityCollector(store, nil, lister)
	c.SetOwner("test-db")
	defer c.Stop()

	c.Reconcile()
	time.Sleep(1200 * time.Millisecond)
	if n := cli.LLen(ctx, logKey).Val(); n != 1 || store.count() != 0 {
		t.Fatalf("disabled but consumed: llen=%d saved=%d", n, store.count())
	}
	if cli.Exists(ctx, collectorOwnerKey).Val() != 0 {
		t.Fatal("disabled collector should not hold the owner lock")
	}

	// 打开：立即抢占收集权并消费
	lister.set(false, addr)
	c.Reconcile()
	if v := cli.Get(ctx, collectorOwnerKey).Val(); v != "test-db" {
		t.Fatalf("owner after enable = %q", v)
	}
	deadline := time.Now().Add(5 * time.Second)
	for store.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if store.count() != 1 {
		t.Fatalf("saved = %d, want 1", store.count())
	}

	// 再关闭：立即释放收集权，新日志不再消费
	lister.set(true, addr)
	c.Reconcile()
	if cli.Exists(ctx, collectorOwnerKey).Val() != 0 {
		t.Fatal("owner lock should be released after disable")
	}
	if err := cli.RPush(ctx, logKey, `{"project":"yangloan","env":"test","act_name":"A","trace_id":"t2"}`).Err(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	if n := cli.LLen(ctx, logKey).Val(); n != 1 || store.count() != 1 {
		t.Fatalf("consumed after disable: llen=%d saved=%d", n, store.count())
	}
}
