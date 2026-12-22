package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestFindRootChainCycle(t *testing.T) {
	type calls = map[string][]string
	names := map[string]string{"R1": "甲", "R2": "乙"}
	cases := []struct {
		name             string
		self             []string
		draft, published calls
		want             string // 空表示没有循环
		wantLoads        string // 每层查询的根链 ID
	}{
		{"没有引用根链时不查询", nil, calls{"R2": {"R1"}}, nil, "", ""},
		{"没有循环", []string{"R2", "R3"}, calls{"R2": {"R3"}}, nil, "", "R2,R3"},
		{"引用自己", []string{"R1"}, nil, nil, "R1「甲」 → R1「甲」", ""},
		{"草稿互相引用", []string{"R2"}, calls{"R2": {"R1"}}, nil, "R1「甲」 → R2「乙」（草稿） → R1「甲」", "R2"},
		{"经线上版本多层引用", []string{"R2"}, calls{"R2": {"R3"}}, calls{"R3": {"R1"}},
			"R1「甲」 → R2「乙」（草稿） → R3（线上版本） → R1「甲」", "R2|R3"},
		{"超过执行时的最大嵌套层数也能找到", []string{"R2"}, calls{"R2": {"R3"}, "R3": {"R4"}, "R4": {"R5"}, "R5": {"R6"}, "R6": {"R7"}, "R7": {"R1"}}, nil,
			"R1「甲」 → R2「乙」（草稿） → R3（草稿） → R4（草稿） → R5（草稿） → R6（草稿） → R7（草稿） → R1「甲」", "R2|R3|R4|R5|R6|R7"},
		{"其他根链之间的循环不影响本链，也不会死循环", []string{"R2"}, calls{"R2": {"R3"}, "R3": {"R2"}}, nil, "", "R2|R3"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var loads []string
			path, err := findRootChainCycle("R1", names["R1"], c.self, func(ids []string) (map[string]*rootChainCalls, error) {
				loads = append(loads, strings.Join(ids, ","))
				out := make(map[string]*rootChainCalls)
				for _, id := range ids {
					rc := &rootChainCalls{name: names[id], targets: map[string]bool{}}
					for _, target := range c.draft[id] {
						rc.targets[target] = false
					}
					for _, target := range c.published[id] {
						rc.targets[target] = true
					}
					if len(rc.targets) > 0 {
						out[id] = rc
					}
				}
				return out, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := formatRootChainCycle(path); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if got := strings.Join(loads, "|"); got != c.wantLoads {
				t.Errorf("loads = %q, want %q", got, c.wantLoads)
			}
		})
	}
}

// 查询失败时要返回错误，不能当成没有循环放过。
func TestFindRootChainCycle_LoadError(t *testing.T) {
	want := errors.New("db down")
	_, err := findRootChainCycle("R1", "", []string{"R2"}, func([]string) (map[string]*rootChainCalls, error) { return nil, want })
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

// 只取引用了根链的节点（不看有没有连线），嵌入子链里的也算；未选择目标的不算，重复的只取一次。
func TestRootChainCallTargets(t *testing.T) {
	s := &WorkflowService{}
	got, err := s.rootChainCallTargets(context.Background(), "p", `{"ruleChain":{"id":"R1","additionalInfo":{"embedded_sub_chains":{
		"F1#aa":{"ruleChain":{"id":"F1#aa"},"metadata":{"nodes":[{"id":"N3__a","type":"custom/RootChainCall","configuration":{"target_chain_id":"R4"}}]}}
	}}},"metadata":{"nodes":[
		{"id":"N0__a","type":"custom/ActivityNode","configuration":{"target_chain_id":"R9"}},
		{"id":"N1__a","type":"custom/RootChainCall","configuration":{"target_chain_id":"R2"}},
		{"id":"N1__b","type":"custom/RootChainCall","configuration":{"target_chain_id":"R2"}},
		{"id":"N1__c","type":"custom/RootChainCall","configuration":{}},
		{"id":"N2__a","type":"custom/Loop","configuration":{"loop":{"body_type":"rootchain","body_id":"R3"}}},
		{"id":"F1__a","type":"custom/SubChainCall","configuration":{"ruleChainId":"p:F1","targetId":"p:F1#aa"}}
	],"connections":[]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "R2,R3,R4" {
		t.Errorf("targets = %v, want [R2 R3 R4]", got)
	}
	if got, err := s.rootChainCallTargets(context.Background(), "p", "not json"); err != nil || len(got) != 0 {
		t.Errorf("broken dsl: targets = %v, err = %v, want empty and nil", got, err)
	}
}
