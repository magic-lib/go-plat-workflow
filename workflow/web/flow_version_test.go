package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rulego/rulego/api/types"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
)

func TestFlowReleaseVersion(t *testing.T) {
	if id, v, ok := workflow.ParseReleaseID("R000003@30"); !ok || id != "R000003" || v != "30" {
		t.Fatalf("got %q %s %v", id, v, ok)
	}
	// 草稿执行没有版本标识；格式不对的按草稿处理
	for _, s := range []string{"", "R000003", "@3", "R000003@", "R000003@x", "R000003@0"} {
		if _, _, ok := workflow.ParseReleaseID(s); ok {
			t.Fatalf("%q should not be a release", s)
		}
	}
}

// 发布快照里嵌入的子链应还原出当时的节点、嵌套子链与连线
func TestEmbeddedFlowSubChain(t *testing.T) {
	root := &types.RuleChain{}
	subDSL := `{"ruleChain":{"id":"F000006","name":"银行卡过滤"},"metadata":{"nodes":[
		{"id":"N1__a","type":"custom/Activity","name":"查卡"},
		{"id":"F000007__b","type":"custom/SubChainCall","name":"内层","configuration":{"ruleChainId":"p:F000007"}}],
		"connections":[{"fromId":"N1__a","toId":"F000007__b","type":"Success"}]}}`
	if _, err := engine.EmbedSubChain(root, "F000006", subDSL); err != nil {
		t.Fatal(err)
	}
	dsl, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := embeddedFlowSubChain(string(dsl), "F000006")
	if err != nil || sub == nil {
		t.Fatalf("sub=%v err=%v", sub, err)
	}
	if sub.ChainID != "F000006" || sub.Name != "银行卡过滤" || sub.NodeIDs != "N1__a" || sub.SubChainIDs != "F000007__b" {
		t.Fatalf("unexpected sub chain: %+v", sub)
	}
	if sub.ConnectionsData != `[{"from_id":"N1__a","to_id":"F000007__b","type":"Success"}]` {
		t.Fatalf("connections: %s", sub.ConnectionsData)
	}
	// 快照没有嵌入的子链返回 nil，由调用方改用当前子链
	if sub, err := embeddedFlowSubChain(string(dsl), "F000009"); err != nil || sub != nil {
		t.Fatalf("not embedded: sub=%v err=%v", sub, err)
	}
}

// 根链里引用子链存的是实例 ID，应能按子链 ID 找到
func TestFindFlowShareSubChainByInstanceID(t *testing.T) {
	get := func(_ context.Context, id string) (*workflow.SubChainDef, error) {
		if id == "F000006" {
			return &workflow.SubChainDef{ChainID: id}, nil
		}
		return nil, workflow.ErrSubChainNotFound
	}
	if def, err := findFlowShareSubChain(context.Background(), "F000006__3g1ga", "F000006", get); err != nil || def == nil {
		t.Fatalf("def=%v err=%v", def, err)
	}
}

func TestBuildFlowDotShowsVersion(t *testing.T) {
	d := &flowShareData{Chain: flowShareChain{ChainID: "R1", Name: "链", NodeIDs: "N1", VersionText: "发布版本 v30"}}
	if dot := buildFlowDot(d, time.Now()); !strings.Contains(dot, "发布版本 v30") {
		t.Fatalf("dot should show release version: %s", dot)
	}
}
