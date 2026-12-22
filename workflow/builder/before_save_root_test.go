package builder

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
)

type saveCheckNodeStore struct{ workflow.NodeStore }

func (saveCheckNodeStore) ListByIDs(context.Context, string, []string) ([]*workflow.NodeDef, error) {
	return []*workflow.NodeDef{{NodeID: "N1", Name: "调用根链节点", Type: common.RootChainCallNodeTypeName, Configuration: []byte(`{"target_chain_id":"R2"}`)}}, nil
}

type saveCheckSubStore struct{ workflow.SubChainStore }

func (saveCheckSubStore) ListByIDs(context.Context, string, []string) ([]*workflow.SubChainDef, error) {
	return nil, nil
}

type saveCheckRootStore struct {
	workflow.RootChainStore
	updated int
}

func (s *saveCheckRootStore) Update(context.Context, *workflow.RootChainDef) error {
	s.updated++
	return nil
}

// 校验不通过时错误原样返回且不写库；没有连线的调用节点也要出现在交给校验的 DSL 里。
func TestBuild_BeforeSaveRoot(t *testing.T) {
	store := &saveCheckRootStore{}
	b := NewDSLBuilder(saveCheckNodeStore{}, saveCheckSubStore{}, store)
	req := &workflow.BuildRequest{Project: "p", ChainID: "R1", NodeIDs: []string{"N1__a"}}

	var seen string
	b.SetBeforeSaveRoot(func(_ context.Context, def *workflow.RootChainDef) error {
		seen = def.DSLJSON
		return workflow.ErrRootChainCycle
	})
	if _, err := b.Build(context.Background(), req); !errors.Is(err, workflow.ErrRootChainCycle) {
		t.Fatalf("err = %v, want ErrRootChainCycle", err)
	}
	if store.updated != 0 {
		t.Fatalf("root chain updated %d times, want 0", store.updated)
	}
	if !strings.Contains(seen, `"R2"`) {
		t.Errorf("checked dsl has no call target: %s", seen)
	}

	b.SetBeforeSaveRoot(func(context.Context, *workflow.RootChainDef) error { return nil })
	if _, err := b.Build(context.Background(), req); err != nil || store.updated != 1 {
		t.Fatalf("err = %v, updated = %d, want nil and 1", err, store.updated)
	}
}
