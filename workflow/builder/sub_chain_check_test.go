package builder

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
)

// 编排保存子链：不能用调用根链节点、循环体为根链的循环节点；循环体为子链的可以保存
func TestAssembleSubChain_RejectRootChainCall(t *testing.T) {
	loop := func(bodyType, bodyID string) map[string]map[string]interface{} {
		return map[string]map[string]interface{}{"N2__b": {common.LoopConfigKey: map[string]any{"src": "fixed",
			"value": `{"mode":"foreach","body_type":"` + bodyType + `","body_id":"` + bodyID + `"}`}}}
	}
	act := activityDef("N1", "act", `[]`)
	cases := []struct {
		name      string
		defs      []*workflow.NodeDef
		ids       []string
		overrides map[string]map[string]interface{}
		wantID    string
	}{
		{"call", []*workflow.NodeDef{act, {NodeID: "N3", Type: common.RootChainCallNodeTypeName, Configuration: []byte(`{"target_chain_id":"R1"}`)}}, []string{"N1__a", "N3__c"}, nil, "N3__c"},
		{"loop root", []*workflow.NodeDef{act, {NodeID: "N2", Type: common.LoopNodeTypeName}}, []string{"N1__a", "N2__b"}, loop("rootchain", "R1"), "N2__b"},
		{"loop sub", []*workflow.NodeDef{act, {NodeID: "N2", Type: common.LoopNodeTypeName}}, []string{"N1__a", "N2__b"}, loop("subchain", "F2"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := NewDSLBuilder(&fakeNodes{defs: c.defs}, &fakeSubs{}, nil)
			_, err := b.AssembleSubChain(context.Background(), &workflow.BuildSubChainRequest{
				Project: "p", ChainID: "F1", ChainName: "子链", NodeIDs: c.ids, NodeParamOverrides: c.overrides})
			if c.wantID == "" {
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				return
			}
			if !errors.Is(err, workflow.ErrSubChainCallsRootChain) || !strings.Contains(err.Error(), c.wantID) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestCheckSubChainDSL(t *testing.T) {
	for dsl, bad := range map[string]bool{
		`{"metadata":{"nodes":[{"id":"N1__a","type":"custom/RootChainCall"}]}}`:                                                    true,
		`{"metadata":{"nodes":[{"id":"N1__a","type":"custom/Loop","configuration":{"loop":{"body_type":"rootchain"}}}]}}`:          true,
		`{"metadata":{"nodes":[{"id":"N1__a","type":"custom/Loop","configuration":{"loop":{"items_type":"slice"}}},{"id":"N2"}]}}`: false,
		``: false,
	} {
		if err := CheckSubChainDSL(dsl); errors.Is(err, workflow.ErrSubChainCallsRootChain) != bad {
			t.Fatalf("%s err=%v", dsl, err)
		}
	}
}
