package builder

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rulego/rulego/api/types"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
)

type fakeNodes struct {
	workflow.NodeStore
	defs []*workflow.NodeDef
}

func (f *fakeNodes) ListByIDs(context.Context, string, []string) ([]*workflow.NodeDef, error) {
	return f.defs, nil
}

type fakeSubs struct {
	workflow.SubChainStore
	defs []*workflow.SubChainDef
}

func (f *fakeSubs) ListByIDs(context.Context, string, []string) ([]*workflow.SubChainDef, error) {
	return f.defs, nil
}

func activityDef(id, name, params string) *workflow.NodeDef {
	return &workflow.NodeDef{NodeID: id, Name: name, Type: common.ActivityNodeTypeName,
		Configuration: []byte(`{"namespace":"ns","activity_name":"` + name + `"}`), Params: []byte(params)}
}

func fixedParam(v string) map[string]interface{} {
	return map[string]interface{}{"src": "fixed", "value": v, "private": false, "type": "string"}
}

func nodeJSON(t *testing.T, dsl, id string) string {
	t.Helper()
	var chain types.RuleChain
	if err := json.Unmarshal([]byte(dsl), &chain); err != nil {
		t.Fatal(err)
	}
	for _, n := range chain.Metadata.Nodes {
		if n.Id == id {
			b, _ := json.Marshal(n)
			return string(b)
		}
	}
	return ""
}

// 编辑发布版本：节点定义和子链后来都变了，新版本只应包含用户改过的内容。
func TestAssemble_BaseRelease(t *testing.T) {
	ctx := context.Background()
	const subV1 = `{"ruleChain":{"id":"F1","name":"子链"},"metadata":{"nodes":[{"id":"s1","type":"jsTransform"}]}}`
	nodes := &fakeNodes{defs: []*workflow.NodeDef{
		activityDef("N1", "act1", `[{"key":"a","value":""},{"key":"b","value":""},{"key":"old","value":""}]`),
		activityDef("N2", "act2", `[{"key":"x","value":""}]`),
	}}
	subs := &fakeSubs{defs: []*workflow.SubChainDef{{ChainID: "F1", Name: "子链", DSLJSON: subV1}}}
	b := NewDSLBuilder(nodes, subs, nil)
	newReq := func() *workflow.BuildRequest {
		return &workflow.BuildRequest{Project: "p", ChainID: "R1", ChainName: "链",
			NodeIDs: []string{"N1__a", "N2__b"}, SubChainIDs: []string{"F1__c"},
			Connections: []workflow.ConnectionDef{{FromID: "N1__a", ToID: "N2__b", Type: "Success"}, {FromID: "N2__b", ToID: "F1__c", Type: "Success"}},
			NodeParamOverrides: map[string]map[string]interface{}{
				"N1__a": {"a": fixedParam("1"), "b": fixedParam("2"), "old": fixedParam("3")},
				"N2__b": {"x": fixedParam("9")},
			}}
	}
	v30, err := b.Assemble(ctx, newReq())
	if err != nil {
		t.Fatal(err)
	}
	base := &workflow.RootChainReleaseDef{Version: "30", DSLJSON: v30.DSLJSON, NodeParamOverrides: v30.NodeParamOverrides}

	// 之后：N1 换了 activity、删了 old、加了 fresh；N2 定义被删除；子链内容变了；另有新节点 N3
	nodes.defs = []*workflow.NodeDef{
		activityDef("N1", "act1-new", `[{"key":"a","value":""},{"key":"b","value":""},{"key":"fresh","value":"d"}]`),
		activityDef("N3", "act3", `[]`),
	}
	subs.defs[0].DSLJSON = strings.Replace(subV1, "s1", "s2", 1)

	edit := func(mutate func(*workflow.BuildRequest)) *workflow.RootChainDef {
		t.Helper()
		req := newReq()
		// 编排页不显示已删除的参数 / 节点，不会提交；新参数带默认值提交
		req.NodeParamOverrides = map[string]map[string]interface{}{"N1__a": {"a": fixedParam("1"), "b": fixedParam("2"), "fresh": fixedParam("d")}}
		req.BaseRelease = base
		mutate(req)
		def, err := b.Assemble(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}

	same := edit(func(r *workflow.BuildRequest) {
		// 编排页会重新排序连线，并把未配置的最长执行时间提交为默认值
		r.Connections[0], r.Connections[1] = r.Connections[1], r.Connections[0]
		r.ExecTimeoutSeconds = workflow.DefaultChainExecTimeoutSeconds
	})
	if same.DSLJSON != v30.DSLJSON {
		t.Errorf("没有修改时 DSL 应不变\n got %s\nwant %s", same.DSLJSON, v30.DSLJSON)
	}
	if same.NodeParamOverrides != v30.NodeParamOverrides {
		t.Errorf("没有修改时参数配置应不变\n got %s\nwant %s", same.NodeParamOverrides, v30.NodeParamOverrides)
	}

	changed := edit(func(r *workflow.BuildRequest) {
		r.NodeParamOverrides["N1__a"]["b"] = fixedParam("20")
		r.NodeIDs = append(r.NodeIDs, "N3__d")
	})
	want := strings.Replace(nodeJSON(t, v30.DSLJSON, "N1__a"), `"value":"2"`, `"value":"20"`, 1)
	if got := nodeJSON(t, changed.DSLJSON, "N1__a"); got != want || !strings.Contains(got, `"20"`) {
		t.Errorf("只应改动参数 b\n got %s\nwant %s", got, want)
	}
	for _, id := range []string{"N2__b", "F1__c"} {
		if got, want := nodeJSON(t, changed.DSLJSON, id), nodeJSON(t, v30.DSLJSON, id); got != want || got == "" {
			t.Errorf("节点 %s 应保持快照内容\n got %s\nwant %s", id, got, want)
		}
	}
	if !strings.Contains(nodeJSON(t, changed.DSLJSON, "N3__d"), "act3") {
		t.Error("新加的节点应取最新定义")
	}
	if strings.Contains(changed.DSLJSON, `"s2"`) || !strings.Contains(changed.DSLJSON, `"s1"`) {
		t.Error("子链应保持快照内容")
	}

	removed := edit(func(r *workflow.BuildRequest) { r.NodeIDs = []string{"N1__a"} })
	if nodeJSON(t, removed.DSLJSON, "N2__b") != "" {
		t.Error("编辑时删掉的节点不应保留")
	}
}

// 路由条件：节点定义后来加上的条件不带入，用户改的条件生效。
func TestAssemble_BaseReleaseSwitch(t *testing.T) {
	ctx := context.Background()
	nodes := &fakeNodes{defs: []*workflow.NodeDef{activityDef("N1", "act1", `[]`)}}
	b := NewDSLBuilder(nodes, &fakeSubs{}, nil)
	req := &workflow.BuildRequest{Project: "p", ChainID: "R1", NodeIDs: []string{"N1__a"}}
	v1, err := b.Assemble(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	nodes.defs[0].Configuration = []byte(`{"activity_name":"act1","node_config":{"switch_condition":"later"}}`)
	req.BaseRelease = &workflow.RootChainReleaseDef{Version: "1", DSLJSON: v1.DSLJSON}
	for _, sw := range []string{"", "mine"} {
		req.NodeSwitchOverrides = map[string]string{"N1__a": sw}
		def, err := b.Assemble(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := ReleaseOverrides(&workflow.RootChainReleaseDef{DSLJSON: def.DSLJSON})
		if err != nil || got["N1__a"] != sw {
			t.Errorf("switch = %q, %v, want %q", got["N1__a"], err, sw)
		}
	}
}
