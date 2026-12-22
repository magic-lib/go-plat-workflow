package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"

	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
	"github.com/rs/zerolog/log"
)

// maxBackgroundFlows 单个实例同时在后台执行的流程数上限（no_wait 调用），超出时拒绝，由调用方重试。
const maxBackgroundFlows = 200

var (
	// ErrBackgroundFlowBusy 后台执行的流程数已达上限
	ErrBackgroundFlowBusy = errors.New("后台执行的流程数已达上限，请稍后重试")
	// ErrBackgroundFlowClosed 服务正在停止，不再接收后台执行的流程
	ErrBackgroundFlowClosed = errors.New("服务正在停止，请稍后重试")
)

// backgroundFlows 管理后台执行的流程：限制并发数，停机时等待已接收的流程执行完。
type backgroundFlows struct {
	mu      sync.Mutex
	limit   int
	running int
	closed  bool
	wg      sync.WaitGroup
}

func newBackgroundFlows(limit int) *backgroundFlows {
	return &backgroundFlows{limit: limit}
}

// Go 在后台执行 task；已达并发上限或已停止接收时返回错误，task 不会执行。
func (b *backgroundFlows) Go(task func()) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBackgroundFlowClosed
	}
	if b.running >= b.limit {
		return ErrBackgroundFlowBusy
	}
	b.running++
	b.wg.Add(1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Msgf("background flow panic recovered: %v\n%s", r, debug.Stack())
			}
			b.mu.Lock()
			b.running--
			b.mu.Unlock()
			b.wg.Done()
		}()
		task()
	}()
	return nil
}

// CloseAndWait 停止接收新流程，并等待已接收的流程执行完，最长到 ctx 截止。
func (b *backgroundFlows) CloseAndWait(ctx context.Context) error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()

	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		b.mu.Lock()
		running := b.running
		b.mu.Unlock()
		if running == 0 {
			return nil
		}
		return fmt.Errorf("还有 %d 个后台流程未执行完: %w", running, ctx.Err())
	}
}

// InvokeRootChainNoWait 检查通过后立即返回，流程在后台执行。
// 根链不存在、未发布、缺少入参、环境配置不可用、后台并发已满等会直接返回错误，此时流程不会执行；
// 返回 nil 后，执行结果（含执行失败、panic）通过 onDone 通知一次。
func (s *WorkflowService) InvokeRootChainNoWait(ctx context.Context, project, chainKey, envName, traceId string, payload map[string]any, onDone func(result any, err error)) error {
	ctx = nodemock.WithoutConfigs(ctx)
	ruleChain, actConfig, err := s.resolvePublishedRootChain(ctx, project, chainKey)
	if err != nil {
		return err
	}
	if err := s.checkAllNodesArguments(ruleChain.Metadata.Nodes, payload); err != nil {
		return err
	}
	if _, err := s.GetRedisConnect(ctx, project, envName); err != nil {
		return fmt.Errorf("resolve redis config failed: %w", err)
	}
	// 调用方返回后可能仍在读 payload（如写入接口响应和日志），后台执行用独立副本，避免并发读写 map
	bgPayload, err := clonePayload(payload)
	if err != nil {
		return err
	}
	// 请求结束后 ctx 会被取消，后台执行只保留其中的值
	bgCtx := context.WithoutCancel(ctx)
	return s.bgFlows.Go(func() {
		runFlowAndNotify(func() (any, error) {
			return s.ExecuteRootChainByID(bgCtx, ruleChain, bgPayload, project, envName, traceId, actConfig)
		}, onDone)
	})
}

// runFlowAndNotify 执行流程并通知一次结果；执行中 panic 转成错误通知，避免流程无声消失。
func runFlowAndNotify(run func() (any, error), onDone func(result any, err error)) {
	result, err := func() (result any, err error) {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Msgf("background flow panic recovered: %v\n%s", r, debug.Stack())
				result, err = nil, fmt.Errorf("流程执行 panic: %v", r)
			}
		}()
		return run()
	}()
	if onDone != nil {
		onDone(result, err)
	}
}

// clonePayload 深拷贝入参（入参来自 JSON 请求体，按 JSON 拷贝不丢信息）。
func clonePayload(payload map[string]any) (map[string]any, error) {
	out := map[string]any{}
	if len(payload) == 0 {
		return out, nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("copy payload failed: %w", err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("copy payload failed: %w", err)
	}
	return out, nil
}

// WaitBackgroundFlows 停止接收新的后台流程，并等待已接收的执行完，最长到 ctx 截止。
func (s *WorkflowService) WaitBackgroundFlows(ctx context.Context) error {
	return s.bgFlows.CloseAndWait(ctx)
}
