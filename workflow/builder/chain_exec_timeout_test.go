package builder

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/rulego/rulego/api/types"
)

// TestInjectChainExecTimeout 验证最长执行时间写入 DSL additionalInfo，序列化往返后能读回；
// 未配置（<=0）时不写入并清掉旧值。
func TestInjectChainExecTimeout(t *testing.T) {
	rc := &types.RuleChain{RuleChain: types.RuleChainBaseInfo{ID: "R1", Root: true}}
	injectChainExecTimeout(rc, 120)
	if v, ok := rc.RuleChain.GetAdditionalInfo(workflow.ChainExecTimeoutDSLKey); !ok || v != 120 {
		t.Fatalf("最长执行时间未写入 DSL，got %v ok=%v", v, ok)
	}

	b, err := json.Marshal(rc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back types.RuleChain
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := workflow.ChainExecTimeoutSeconds(back.RuleChain.AdditionalInfo); got != 120 {
		t.Fatalf("序列化往返后应读到 120，got %d", got)
	}

	injectChainExecTimeout(rc, 0)
	if _, ok := rc.RuleChain.GetAdditionalInfo(workflow.ChainExecTimeoutDSLKey); ok {
		t.Fatalf("未配置时不应残留 exec_timeout_seconds")
	}
	if got := workflow.ChainExecTimeoutSeconds(rc.RuleChain.AdditionalInfo); got != workflow.DefaultChainExecTimeoutSeconds {
		t.Fatalf("未配置时应按默认 %d 秒，got %d", workflow.DefaultChainExecTimeoutSeconds, got)
	}
}

// TestBuildRejectsInvalidExecTimeout 验证组装根链时非法的最长执行时间直接报错，不会写进 DSL。
func TestBuildRejectsInvalidExecTimeout(t *testing.T) {
	b := &DSLBuilder{}
	for _, sec := range []int{-1, workflow.MaxChainExecTimeoutSeconds + 1} {
		_, err := b.Build(context.Background(), &workflow.BuildRequest{
			Project:            "p",
			ChainID:            "R1",
			NodeIDs:            []string{"N000001"},
			ExecTimeoutSeconds: sec,
		})
		if !errors.Is(err, workflow.ErrDSLBuildFailed) {
			t.Fatalf("seconds=%d: 应返回 ErrDSLBuildFailed，got %v", sec, err)
		}
	}
}
