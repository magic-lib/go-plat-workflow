package service

import (
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// 根链草稿引用子链 F1，F1 嵌套引用 F2，F2 里有 activity：子链和 activity 都归属该根链；DSL 解析失败时回退 sub_chain_ids。
func TestIndexDraftChainRefs(t *testing.T) {
	subByID := map[string]*workflow.SubChainDef{
		"F1": {ChainID: "F1", DSLJSON: `{"ruleChain":{"id":"F1"},"metadata":{"nodes":[{"id":"F2__a","type":"flow","configuration":{"ruleChainId":"F2"}}]}}`},
		"F2": {ChainID: "F2", DSLJSON: `{"ruleChain":{"id":"F2"},"metadata":{"nodes":[{"id":"N1__b","type":"custom/Activity","configuration":{"node_config":{"act_namespace":"ns","act_name":"act"}}}]}}`},
		"F3": {ChainID: "F3", DSLJSON: `{"ruleChain":{"id":"F3"},"metadata":{"nodes":[]}}`},
	}
	idx := newRefIndex()
	indexDraftChainRefs(idx, `{"ruleChain":{"id":"R1"},"metadata":{"nodes":[{"id":"F1__x","type":"flow","configuration":{"ruleChainId":"F1"}}]}}`, "", "", subByID, &workflow.PublishedRootChainRef{ChainID: "R1"})
	indexDraftChainRefs(idx, `bad-json`, "", "F3__y", subByID, &workflow.PublishedRootChainRef{ChainID: "R2"})

	for sid, root := range map[string]string{"F1": "R1", "F2": "R1", "F3": "R2"} {
		if _, ok := idx.subChainChains[sid][root]; !ok {
			t.Errorf("sub chain %s should be referenced by %s, got %v", sid, root, idx.subChainChains[sid])
		}
	}
	if _, ok := idx.activityChains["ns\x00act"]["R1"]; !ok {
		t.Errorf("activity ns/act should be referenced by R1, got %v", idx.activityChains)
	}
	if _, ok := idx.nodeChains["N1"]["R1"]; !ok {
		t.Errorf("node N1 should be referenced by R1, got %v", idx.nodeChains)
	}
}

// 已发布引用标为已发布，只在草稿里引用的标为草稿；名称优先取根链当前名称；版本取根链当前生效的版本；按根链 ID 排序。
func TestRootChainUsageMerge(t *testing.T) {
	u := &rootChainUsage{
		roots:     map[string]*workflow.RootChainDef{"R1": {ChainID: "R1", Name: "根链一"}, "R2": {ChainID: "R2", Name: "根链二"}},
		effective: map[string]string{"R2": "5"},
	}
	published := []*workflow.PublishedRootChainRef{{ChainID: "R2", Name: "旧名", Version: "3"}}
	draft := map[string]*workflow.PublishedRootChainRef{"R2": {ChainID: "R2"}, "R1": {ChainID: "R1"}}

	got := u.merge(published, draft)
	if len(got) != 2 {
		t.Fatalf("want 2 refs, got %d", len(got))
	}
	if got[0].ChainID != "R1" || got[0].Published || got[0].Name != "根链一" || got[0].EffectiveVersion != "" {
		t.Errorf("R1 want draft 根链一 no version, got %+v", got[0])
	}
	if got[1].ChainID != "R2" || !got[1].Published || got[1].EffectiveVersion != "5" || got[1].Name != "根链二" {
		t.Errorf("R2 want published effective v5 根链二, got %+v", got[1])
	}
	if u.merge(nil, nil) != nil {
		t.Errorf("no refs should return nil")
	}
}

// 根链引用：调用根链节点、循环体为根链的循环节点、以及子链里的调用节点都算；同一根链多处调用只计一次；
// 循环体为子链、调用节点未选目标时不算根链引用。
func TestIndexDraftRootChainCalls(t *testing.T) {
	subByID := map[string]*workflow.SubChainDef{
		"F1": {ChainID: "F1", DSLJSON: `{"ruleChain":{"id":"F1"},"metadata":{"nodes":[{"id":"N3__a","type":"custom/RootChainCall","configuration":{"target_chain_id":"R4"}}]}}`},
	}
	idx := newRefIndex()
	indexDraftChainRefs(idx, `{"ruleChain":{"id":"R1"},"metadata":{"nodes":[
		{"id":"N1__a","type":"custom/RootChainCall","configuration":{"target_chain_id":"R2"}},
		{"id":"N1__b","type":"custom/RootChainCall","configuration":{"target_chain_id":"R2"}},
		{"id":"N1__c","type":"custom/RootChainCall","configuration":{}},
		{"id":"N2__a","type":"custom/Loop","configuration":{"loop":{"body_type":"rootchain","body_id":"R3"}}},
		{"id":"N2__b","type":"custom/Loop","configuration":{"loop":{"body_type":"subchain","body_id":"F1"}}}
	]}}`, "", "", subByID, &workflow.PublishedRootChainRef{ChainID: "R1"})
	indexDraftChainRefs(idx, `{"ruleChain":{"id":"R5"},"metadata":{"nodes":[{"id":"N1__d","type":"custom/RootChainCall","configuration":{"target_chain_id":"R2"}}]}}`,
		"", "", subByID, &workflow.PublishedRootChainRef{ChainID: "R5"})

	want := map[string][]string{"R2": {"R1", "R5"}, "R3": {"R1"}, "R4": {"R1"}}
	if len(idx.callChains) != len(want) {
		t.Errorf("callChains = %v, want keys %v", idx.callChains, want)
	}
	for target, callers := range want {
		refs := sortedRefs(idx.callChains, target)
		got := make([]string, 0, len(refs))
		for _, r := range refs {
			got = append(got, r.ChainID)
		}
		if strings.Join(got, ",") != strings.Join(callers, ",") {
			t.Errorf("root chain %s callers = %v, want %v", target, got, callers)
		}
	}
}
