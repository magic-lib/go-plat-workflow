package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-utils/utils"
)

type fakeSubscriber struct {
	failOnce map[string]bool // 第一次订阅失败的 activity
	subs     map[string]int
	starts   int
}

func (f *fakeSubscriber) SubscribeActivity(ns, name string, _ utils.ContextAnyHandler) error {
	k := ns + "|" + name
	if f.failOnce[k] {
		delete(f.failOnce, k)
		return errors.New("subscribe failed")
	}
	f.subs[k]++
	return nil
}

func (f *fakeSubscriber) Start() error {
	f.starts++
	return nil
}

// 拿 worker 失败时重试；worker 只创建一次；重试只订阅失败的 activity；重复与无处理函数的不进入重试。
func TestActivityRegistrarRetriesOnlyFailed(t *testing.T) {
	h := func(ctx context.Context, data any) (any, error) { return nil, nil }
	sub := &fakeSubscriber{failOnce: map[string]bool{"ns|b": true}, subs: map[string]int{}}
	getCalls := 0
	getWorker := func(ctx context.Context) (activitySubscriber, error) {
		getCalls++
		if getCalls == 1 {
			return nil, errors.New("platform not ready")
		}
		return sub, nil
	}
	r := newActivityRegistrar(getWorker, []*RegActivityInfo{
		{Namespace: "ns", ActivityName: "a", ActivityHandler: h},
		{Namespace: "ns", ActivityName: "b", ActivityHandler: h},
		{Namespace: "ns", ActivityName: "a", ActivityHandler: h}, // 重复
		{Namespace: "ns", ActivityName: "c"},                     // 无处理函数
	})
	ctx := context.Background()
	if err := r.run(ctx); err == nil {
		t.Fatal("平台未就绪时应返回错误")
	}
	if err := r.run(ctx); err == nil {
		t.Fatal("b 订阅失败时应返回错误")
	}
	if err := r.run(ctx); err != nil {
		t.Fatalf("重试后应全部成功: %v", err)
	}
	if getCalls != 2 {
		t.Fatalf("worker 应只成功创建一次, getWorker 调用 %d 次", getCalls)
	}
	if sub.subs["ns|a"] != 1 || sub.subs["ns|b"] != 1 || sub.subs["ns|c"] != 0 {
		t.Fatalf("订阅次数不对: %v", sub.subs)
	}
	if sub.starts != 2 {
		t.Fatalf("每轮有新订阅才启动一次, starts=%d", sub.starts)
	}
	if err := r.run(ctx); err != nil || sub.starts != 2 {
		t.Fatalf("全部完成后再调用不应重复订阅或启动: err=%v starts=%d", err, sub.starts)
	}
}

// 平台刚启动时按运行时间折算期望心跳次数，满 1 分钟后恢复 6 次。
func TestExpectedHeartbeatsAfterStart(t *testing.T) {
	now := time.Now().Unix()
	c := &ActivityCollector{startedAt: time.Unix(now, 0)}
	cases := map[int64]int{0: 1, 9: 1, 10: 2, 25: 3, 59: 6, 600: 6}
	for elapsed, want := range cases {
		if got := c.expectedHeartbeats(now + elapsed); got != want {
			t.Errorf("运行 %ds: got %d want %d", elapsed, got, want)
		}
	}
	if got := (&ActivityCollector{}).expectedHeartbeats(now); got != heartbeatExpectedPerWindow {
		t.Errorf("未记录启动时间应按 %d 次: got %d", heartbeatExpectedPerWindow, got)
	}
}
