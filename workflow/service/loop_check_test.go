package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/rulego/rulego/api/types"
)

func loopNode(id, bodyType, bodyID string) *types.RuleNode {
	return &types.RuleNode{
		Id:   id,
		Type: common.LoopNodeTypeName,
		Configuration: types.Configuration{
			common.LoopConfigField: map[string]any{"mode": "foreach", "body_type": bodyType, "body_id": bodyID},
		},
	}
}

func TestFlowTargets_IncludesLoopSubChain(t *testing.T) {
	embeddedLoop := loopNode("N1__d", common.LoopBodySubChain, "S3")
	embeddedLoop.Configuration[common.LoopConfigField].(map[string]any)["body_target"] = "p:S3#abc"
	nodes := []*types.RuleNode{
		{Id: "S1", Type: "flow", Configuration: types.Configuration{"ruleChainId": "p:S1"}},
		loopNode("N1__a", common.LoopBodySubChain, "S2"),
		loopNode("N1__b", common.LoopBodySubChain, "S1"),
		loopNode("N1__c", common.LoopBodyRootChain, "R9"),
		embeddedLoop,
	}
	var got []string
	for _, ft := range engine.FlowTargets(nodes) {
		if ft.Scoped {
			t.Fatalf("loop sub chain should share arguments: %+v", ft)
		}
		got = append(got, ft.SubChainID+"/"+ft.TargetID)
	}
	if strings.Join(got, ",") != "S1/S1,S2/S2,S3/S3#abc" {
		t.Fatalf("got %v", got)
	}
}

func TestRootChainCallTarget(t *testing.T) {
	if target, label, ok := rootChainCallTarget(loopNode("N1__a", common.LoopBodyRootChain, "R9")); !ok || target != "R9" || label != "循环节点" {
		t.Fatalf("target=%s label=%s ok=%v", target, label, ok)
	}
	if _, _, ok := rootChainCallTarget(loopNode("N1__a", common.LoopBodySubChain, "S1")); ok {
		t.Fatalf("sub chain loop should not be a root chain call")
	}
	if target, _, ok := rootChainCallTarget(callNode("N2__a", "R3")); !ok || target != "R3" {
		t.Fatalf("target=%s ok=%v", target, ok)
	}
}

func TestCheckRootChainCalls_LoopSelfCall(t *testing.T) {
	s := &WorkflowService{}
	err := s.checkRootChainCalls(context.Background(), "p", "R1", []*types.RuleNode{loopNode("N1__a", common.LoopBodyRootChain, "R1")})
	if err == nil || !strings.Contains(err.Error(), "循环调用") {
		t.Fatalf("expected self call error, got %v", err)
	}
	err = s.checkRootChainCalls(context.Background(), "p", "R1", []*types.RuleNode{loopNode("N1__a", common.LoopBodyRootChain, "")})
	if err == nil || !strings.Contains(err.Error(), "循环节点 N1__a 未选择") {
		t.Fatalf("expected empty target error, got %v", err)
	}
}

func TestParseReleasedDSL_LoopSubChain(t *testing.T) {
	chain := &types.RuleChain{}
	chain.Metadata.Nodes = []*types.RuleNode{loopNode("N1__a", common.LoopBodySubChain, "S7"), loopNode("N1__b", common.LoopBodyRootChain, "R2")}
	b, _ := json.Marshal(chain)
	_, _, subs, ok := parseReleasedDSL(string(b))
	if !ok || strings.Join(subs, ",") != "S7" {
		t.Fatalf("subs=%v ok=%v", subs, ok)
	}
}

func TestCollectSubChains_EmbeddedLoopBody(t *testing.T) {
	chain := &types.RuleChain{}
	eid, err := engine.EmbedSubChain(chain, "S5", `{"ruleChain":{"id":"S5"},"metadata":{"nodes":[{"id":"b1","type":"custom/Activity","configuration":{"arguments":[{"key":"m","value":"{{arguments.mobile}}"}]}}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	n := loopNode("N1__a", common.LoopBodySubChain, "S5")
	n.Configuration[common.LoopConfigField].(map[string]any)["body_target"] = "p:" + eid
	chain.Metadata.Nodes = []*types.RuleNode{n}

	s := &WorkflowService{}
	subs, subNodes, argNodes, err := s.collectSubChainsWithArgNodes(context.Background(), "p", chain)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 || subs[0].RuleChain.ID != eid || len(subNodes) != 1 {
		t.Fatalf("subs=%d nodes=%d", len(subs), len(subNodes))
	}
	// 循环体与外层链共用入参：子链里的 {{arguments.mobile}} 算作本链入参
	if len(argNodes) != 1 || argNodes[0].Id != "b1" {
		t.Fatalf("argNodes=%v", argNodes)
	}
}

func TestCheckLoopNodes(t *testing.T) {
	n := loopNode("N1__a", common.LoopBodySubChain, "S1")
	if err := checkLoopNodes([]*types.RuleNode{n}); err == nil || !strings.Contains(err.Error(), "loop_items") || !strings.Contains(err.Error(), "N1__a") {
		t.Fatalf("expected missing loop_items error, got %v", err)
	}
	n.Configuration["arguments"] = []any{map[string]any{"key": "loop_items", "value": "{{steps.N0__x.responses.list}}"}}
	if err := checkLoopNodes([]*types.RuleNode{n, {Id: "N2", Type: common.ActivityNodeTypeName}}); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	w := loopNode("N1__b", common.LoopBodySubChain, "S1")
	w.Configuration[common.LoopConfigField] = map[string]any{"mode": "while", "body_type": "subchain", "body_id": "S1"}
	if err := checkLoopNodes([]*types.RuleNode{w}); err == nil || !strings.Contains(err.Error(), "继续条件") {
		t.Fatalf("expected missing condition error, got %v", err)
	}
}

func TestCollectSubChains_DefLoopBodyScoped(t *testing.T) {
	chain := &types.RuleChain{}
	eid, err := engine.EmbedSubChain(chain, "S6", `{"ruleChain":{"id":"S6"},"metadata":{"nodes":[{"id":"b1","type":"custom/Activity","configuration":{"arguments":[{"key":"m","value":"{{arguments.mobile}}"}]}}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	n := &types.RuleNode{Id: "N1__a", Type: common.LoopNodeTypeName, Configuration: types.Configuration{
		common.LoopConfigField: map[string]any{"items_type": "slice", "body_id": "S6", "body_target": eid},
	}}
	chain.Metadata.Nodes = []*types.RuleNode{n}
	s := &WorkflowService{}
	subs, _, argNodes, err := s.collectSubChainsWithArgNodes(context.Background(), "p", chain)
	if err != nil {
		t.Fatal(err)
	}
	// 节点定义方式按参数映射传参：子链会被收集，但子链里的入参不算外层链的入参
	if len(subs) != 1 || len(argNodes) != 0 {
		t.Fatalf("subs=%d argNodes=%d", len(subs), len(argNodes))
	}

	// 发布校验：子链必填参数 mobile 没有映射时报错，映射后通过
	if err := s.checkLoopBodyArgs(context.Background(), "p", chain, chain.Metadata.Nodes); err == nil ||
		!strings.Contains(err.Error(), "mobile") || !strings.Contains(err.Error(), "N1__a") {
		t.Fatalf("expected unmapped param error, got %v", err)
	}
	n.Configuration[common.LoopConfigField].(map[string]any)["arg_mapping"] = []any{map[string]any{"key": "mobile", "value": "{{arguments._loop.item.phone}}"}}
	if err := s.checkLoopBodyArgs(context.Background(), "p", chain, chain.Metadata.Nodes); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	// 按实例配置的循环（共用入参）不做映射校验
	if err := s.checkLoopBodyArgs(context.Background(), "p", chain, []*types.RuleNode{loopNode("N2__b", common.LoopBodySubChain, "S6")}); err != nil {
		t.Fatalf("legacy loop should be skipped: %v", err)
	}
}
