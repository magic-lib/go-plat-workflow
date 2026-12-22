package service

import (
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// callIndex 按 调用方 → 目标列表 构造根链引用索引。
func callIndex(calls map[string][]string) *publishedRefIndex {
	idx := newRefIndex()
	for caller, targets := range calls {
		for _, t := range targets {
			addRef(idx.callChains, t, &workflow.PublishedRootChainRef{ChainID: caller})
		}
	}
	return idx
}

func TestFindRootChainCycle(t *testing.T) {
	roots := map[string]*workflow.RootChainDef{"R1": {ChainID: "R1", Name: "甲"}, "R2": {ChainID: "R2", Name: "乙"}}
	cases := []struct {
		name             string
		draft, published map[string][]string
		want             string // 空表示没有循环
	}{
		{"没有循环", map[string][]string{"R1": {"R2", "R3"}, "R2": {"R3"}}, nil, ""},
		{"引用自己", map[string][]string{"R1": {"R1"}}, nil, "R1「甲」 → R1「甲」"},
		{"草稿互相引用", map[string][]string{"R1": {"R2"}, "R2": {"R1"}}, nil, "R1「甲」 → R2「乙」（草稿） → R1「甲」"},
		{"经线上版本多层引用", map[string][]string{"R1": {"R2"}, "R2": {"R3"}}, map[string][]string{"R3": {"R1"}},
			"R1「甲」 → R2「乙」（草稿） → R3（线上版本） → R1「甲」"},
		{"超过执行时的最大嵌套层数也能找到", map[string][]string{"R1": {"R2"}, "R2": {"R3"}, "R3": {"R4"}, "R4": {"R5"}, "R5": {"R6"}, "R6": {"R7"}, "R7": {"R1"}}, nil,
			"R1「甲」 → R2「乙」（草稿） → R3（草稿） → R4（草稿） → R5（草稿） → R6（草稿） → R7（草稿） → R1「甲」"},
		{"草稿已去掉引用，自己的线上版本不算", map[string][]string{"R2": {"R1"}}, map[string][]string{"R1": {"R2"}}, ""},
		{"其他根链之间的循环不影响本链，也不会死循环", map[string][]string{"R1": {"R2"}, "R2": {"R3"}, "R3": {"R2"}}, nil, ""},
		{"未选择目标的调用节点不算", map[string][]string{"R1": {""}, "": {"R1"}}, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ""
			if path := findRootChainCycle("R1", callIndex(c.draft), callIndex(c.published)); len(path) > 0 {
				got = formatRootChainCycle("R1", path, roots)
			}
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestReplaceRootChain(t *testing.T) {
	old := []*workflow.RootChainDef{{ChainID: "R1", Name: "旧"}, {ChainID: "R2"}}
	got := replaceRootChain(old, &workflow.RootChainDef{ChainID: "R1", Name: "新"})
	if len(got) != 2 || got[0].ChainID != "R2" || got[1].Name != "新" || old[0].Name != "旧" {
		t.Errorf("replace result = %+v", got)
	}
	if got = replaceRootChain(old, &workflow.RootChainDef{ChainID: "R3"}); len(got) != 3 {
		t.Errorf("append result len = %d, want 3", len(got))
	}
}
