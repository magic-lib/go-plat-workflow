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
