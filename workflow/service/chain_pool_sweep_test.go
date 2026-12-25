package service

import (
	"fmt"
	"testing"
	"time"

	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/rulego/rulego"
	"github.com/rulego/rulego/api/types"
	"github.com/rulego/rulego/components/action"
)

// 旧版本上还有流程没跑完时，清理不能卡住触发它的请求；流程跑完后旧版本要从引擎池移除。
func TestSweepChainPoolDoesNotBlock(t *testing.T) {
	const fn, oldKey = "test_sweep_wait", "test-sweep@1"
	started, release := make(chan struct{}), make(chan struct{})
	action.Functions.Register(fn, func(ctx types.RuleContext, msg types.RuleMsg) {
		close(started)
		<-release
		ctx.TellSuccess(msg)
	})
	defer action.Functions.UnRegister(fn)
	ins, err := rulego.New(oldKey, []byte(`{"ruleChain":{"id":"R1"},"metadata":{"nodes":[{"id":"n","type":"functions","configuration":{"functionName":"`+fn+`"}}],"connections":[]}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer rulego.Del(oldKey)
	finished := make(chan struct{})
	ins.OnMsg(types.NewMsg(0, "T", types.JSON, types.NewMetadata(), "{}"), types.WithOnEnd(func(types.RuleContext, types.RuleMsg, error, string) { close(finished) }))
	<-started

	// 超出默认保留数量，且队首已等满存活时间
	e := &chainPoolEntry{current: "9", versions: map[string]*poolVersionEntry{}, waitStart: time.Now().Add(-24 * time.Hour)}
	for i := 1; i <= 9; i++ {
		v := fmt.Sprint(i)
		e.versions[v] = &poolVersionEntry{PoolKey: "test-sweep@" + v, Version: v, PublishedAt: time.Unix(int64(i), 0)}
	}
	s := &WorkflowService{chainPoolVersions: cmap.New[*chainPoolEntry]()}
	s.chainPoolVersions.Set("k", e)

	swept := make(chan struct{})
	go func() { s.sweepChainPool("k"); close(swept) }()
	select {
	case <-swept:
	case <-time.After(2 * time.Second):
		t.Error("清理旧版本卡住了调用方")
	}
	e.mu.Lock()
	if len(e.versions) != 8 || e.versions["1"] != nil {
		t.Errorf("应只移除最早发布的一个版本，剩余 %d 个", len(e.versions))
	}
	e.mu.Unlock()
	select {
	case <-finished:
		t.Error("旧版本上的流程不应被提前中断")
	default:
	}

	close(release)
	<-finished
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := rulego.Get(oldKey); !ok {
			return
		}
		if time.Now().After(end) {
			t.Fatal("流程跑完后旧版本应从引擎池移除")
		}
	}
}

// 旧版本正在停止、流程还没跑完时回滚到它：新请求要用重新加载的一份执行，不能报错；旧流程跑完后也不能把新的一份移除。
func TestRollbackToStoppingVersion(t *testing.T) {
	const fn = "test_rollback_wait"
	started, release := make(chan struct{}, 1), make(chan struct{})
	action.Functions.Register(fn, func(ctx types.RuleContext, msg types.RuleMsg) {
		if msg.Type == "OLD" {
			started <- struct{}{}
			<-release
		}
		ctx.TellSuccess(msg)
	})
	defer action.Functions.UnRegister(fn)

	s := &WorkflowService{chainPoolVersions: cmap.New[*chainPoolEntry]()}
	load := func(version string) (string, types.RuleEngine) {
		key := s.trackPoolVersion("test-rollback", version, time.UnixMilli(1))
		ins, err := rulego.New(key, []byte(`{"ruleChain":{"id":"R1"},"metadata":{"nodes":[{"id":"n","type":"functions","configuration":{"functionName":"`+fn+`"}}],"connections":[]}}`))
		if err != nil {
			t.Fatal(err)
		}
		return key, ins
	}
	oldKey, old := load("1")
	if key, _ := load("1"); key != oldKey {
		t.Error("同一版本没有被清理时应一直用同一个引擎")
	}
	oldErr := make(chan error, 1)
	old.OnMsg(types.NewMsg(0, "OLD", types.JSON, types.NewMetadata(), "{}"), types.WithOnEnd(func(_ types.RuleContext, _ types.RuleMsg, err error, _ string) { oldErr <- err }))
	<-started

	// 切到版本 2 后清理版本 1，此时它的流程还没跑完
	load("2")
	e, _ := s.chainPoolVersions.Get("test-rollback")
	e.mu.Lock()
	delete(e.versions, "1")
	e.mu.Unlock()
	stopped := make(chan struct{})
	go func() { s.stopAndDropVersion(oldKey, "test-rollback", "1"); close(stopped) }()
	time.Sleep(200 * time.Millisecond)

	// 回滚到版本 1
	newKey, ins := load("1")
	defer rulego.Del(newKey)
	call := func() (err error) {
		ins.OnMsgAndWait(types.NewMsg(0, "NEW", types.JSON, types.NewMetadata(), "{}"), types.WithOnEnd(func(_ types.RuleContext, _ types.RuleMsg, e error, _ string) { err = e }))
		return err
	}
	if err := call(); err != nil {
		t.Errorf("回滚后新请求报错: %v", err)
	}

	close(release)
	if err := <-oldErr; err != nil {
		t.Errorf("旧流程应正常跑完: %v", err)
	}
	<-stopped
	if _, ok := rulego.Get(newKey); !ok {
		t.Error("旧引擎停完后，不应移除重新加载的引擎")
	}
	if err := call(); err != nil {
		t.Errorf("旧引擎停完后新请求报错: %v", err)
	}
	e2, _ := s.chainPoolVersions.Get("test-rollback")
	rulego.Del(e2.versions["2"].PoolKey)
}
