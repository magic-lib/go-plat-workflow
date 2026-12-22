package models

import "testing"

// 子链大类按有无返回值定义判断：有返回值=查询获取，没有=策略执行。
func TestSubChainKindByResponses(t *testing.T) {
	cases := map[string]string{
		`{"ruleChain":{"additionalInfo":{"root_responses":[{"key":"phone","type":"string"}]}}}`: NodeKindCondition,
		`{"ruleChain":{"additionalInfo":{"root_responses":[{"key":" "}]}}}`:                     NodeKindAction,
		`{"ruleChain":{"additionalInfo":{"root_responses":[]}}}`:                                NodeKindAction,
		`{"ruleChain":{"id":"F1"}}`: NodeKindAction,
		``:                          NodeKindAction,
	}
	for dsl, want := range cases {
		if got := (&SubChainModel{DSLJSON: dsl}).ToDef().Kind; got != want {
			t.Errorf("dsl %s: kind=%q, want %q", dsl, got, want)
		}
	}
}
