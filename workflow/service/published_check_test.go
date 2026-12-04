package service

import (
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// 构造一个发布 DSL：含两个活动节点（带实例后缀 id）、一个 flow 子链引用节点。
const testReleaseDSL = `{
  "ruleChain": {"id":"rc1","name":"根链"},
  "metadata": {
    "nodes": [
      {"id":"node_a__0","type":"custom/Activity","configuration":{"node_config":{"stages":[[{"act_namespace":"ns1","act_name":"actA"}],[{"act_namespace":"ns1","act_name":"actB"}]],"act_namespace":"ns1","act_name":"entry"}}},
      {"id":"node_b","type":"custom/Activity","configuration":{"node_config":{"act_namespace":"ns2","act_name":"actC"}}},
      {"id":"sub_1__0","type":"flow","configuration":{"ruleChainId":"sre:sub_x"}},
      {"id":"node_c__2","type":"custom/Sleep","configuration":{}}
    ],
    "connections": []
  }
}`

func TestParseReleasedDSL_Nodes(t *testing.T) {
	nodes, _, subIDs, ok := parseReleasedDSL(testReleaseDSL)
	if !ok {
		t.Fatal("parseReleasedDSL failed")
	}
	for _, want := range []string{"node_a", "node_b", "sub_1", "node_c"} {
		if _, found := nodes[want]; !found {
			t.Fatalf("expect node %q collected, got %v", want, nodes)
		}
	}
	if len(nodes) != 4 {
		t.Fatalf("expect 4 nodes, got %d: %v", len(nodes), nodes)
	}
	if len(subIDs) != 1 || subIDs[0] != "sub_x" {
		t.Fatalf("expect sub chain [sub_x], got %v", subIDs)
	}
}

func TestParseReleasedDSL_Activities(t *testing.T) {
	_, activities, _, ok := parseReleasedDSL(testReleaseDSL)
	if !ok {
		t.Fatal("parseReleasedDSL failed")
	}
	want := map[string]bool{
		"ns1\x00actA":  true,
		"ns1\x00actB":  true,
		"ns1\x00entry": true,
		"ns2\x00actC":  true,
	}
	if len(activities) != len(want) {
		t.Fatalf("expect %d activities, got %d: %v", len(want), len(activities), activities)
	}
	for k := range want {
		if _, found := activities[k]; !found {
			t.Fatalf("expect activity %q collected, got %v", k, activities)
		}
	}
}

func TestParseReleasedDSL_Invalid(t *testing.T) {
	if _, _, _, ok := parseReleasedDSL("not-json"); ok {
		t.Fatal("expect invalid DSL to return ok=false")
	}
}

func TestBaseNodeID(t *testing.T) {
	cases := map[string]string{
		"node_a__0": "node_a",
		"node_a":    "node_a",
		"a__1__2":   "a",
		"":          "",
	}
	for in, want := range cases {
		if got := baseNodeID(in); got != want {
			t.Fatalf("baseNodeID(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestFlowSubChainID(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{`{"ruleChainId":"sre:sub_x"}`, "sub_x"},
		{`{"ruleChainId":"sub_y"}`, "sub_y"},
		{`{}`, ""},
		{``, ""},
		{`bad-json`, ""},
	}
	for _, c := range cases {
		if got := flowSubChainID([]byte(c.raw)); got != c.want {
			t.Fatalf("flowSubChainID(%q)=%q, want %q", c.raw, got, c.want)
		}
	}
}

func TestSplitCSV(t *testing.T) {
	if got := splitCSV(""); len(got) != 0 {
		t.Fatalf("expect empty, got %v", got)
	}
	got := splitCSV(" a , b ,,c ")
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("unexpected split result: %v", got)
	}
}

// 子链 → 节点引用：按 DSL 节点去实例后缀统计，按子链 ID 排序；DSL 非法时回退 node_ids。
func TestSubChainNodeRefs(t *testing.T) {
	chains := []*workflow.SubChainDef{
		{ChainID: "F2", Name: "子链2", DSLJSON: `{"metadata":{"nodes":[{"id":"N1__ab12c","type":"custom/Activity"},{"id":"N2","type":"custom/Activity"}]}}`},
		{ChainID: "F1", Name: "子链1", DSLJSON: `{"metadata":{"nodes":[{"id":"N1__zz9","type":"custom/Activity"},{"id":"N1__yy8","type":"custom/Activity"}]}}`},
		{ChainID: "F3", Name: "子链3", DSLJSON: `{`, NodeIDs: "N3__x1, N1"},
		nil,
		{ChainID: "", DSLJSON: `{"metadata":{"nodes":[{"id":"N9"}]}}`},
	}
	refs := subChainNodeRefs(chains)
	got := func(id string) []string {
		var out []string
		for _, r := range refs[id] {
			out = append(out, r.ChainID+"/"+r.Name)
		}
		return out
	}
	if g := got("N1"); len(g) != 3 || g[0] != "F1/子链1" || g[1] != "F2/子链2" || g[2] != "F3/子链3" {
		t.Fatalf("N1 refs=%v", g)
	}
	if g := got("N2"); len(g) != 1 || g[0] != "F2/子链2" {
		t.Fatalf("N2 refs=%v", g)
	}
	if g := got("N3"); len(g) != 1 || g[0] != "F3/子链3" {
		t.Fatalf("N3 refs=%v", g)
	}
	if g := got("N9"); len(g) != 0 {
		t.Fatalf("N9 refs=%v", g)
	}
}
