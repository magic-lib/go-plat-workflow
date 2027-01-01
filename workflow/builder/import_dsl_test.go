package builder

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
)

type importNodeStore struct {
	workflow.NodeStore
	defs map[string]*workflow.NodeDef
}

func (s importNodeStore) ListByIDs(_ context.Context, _ string, ids []string) (out []*workflow.NodeDef, _ error) {
	for _, id := range ids {
		if d := s.defs[id]; d != nil {
			out = append(out, d)
		}
	}
	return out, nil
}

type importSubStore struct{ workflow.SubChainStore }

func (importSubStore) ListByIDs(_ context.Context, _ string, ids []string) (out []*workflow.SubChainDef, _ error) {
	for _, id := range ids {
		if id == "F1" {
			out = append(out, &workflow.SubChainDef{ChainID: "F1", Name: "子链", DSLJSON: `{"ruleChain":{"id":"F1"},"metadata":{"nodes":[],"connections":[]}}`})
		}
	}
	return out, nil
}

func importTestBuilder() *DSLBuilder {
	return NewDSLBuilder(importNodeStore{defs: map[string]*workflow.NodeDef{
		"N1": {NodeID: "N1", Name: "查订单", Type: common.ActivityNodeTypeName,
			Configuration: []byte(`{"node_config":{"activities":[]},"responses":[{"key":"b"},{"key":"a"}]}`),
			Params:        []byte(`[{"key":"uid","value":"","policy":"frontend"},{"key":"size","value":"10","policy":"frontend"},{"key":"mode","value":"x","policy":"frontend"}]`)},
		"N2": {NodeID: "N2", Name: "条件判断", Type: common.CondSwitchNodeTypeName},
		"N3": {NodeID: "N3", Name: "调用根链", Type: common.RootChainCallNodeTypeName},
	}}, importSubStore{}, nil)
}

func importTestRequest() *workflow.BuildRequest {
	fixed := func(v string) map[string]any { return map[string]any{"src": "fixed", "value": v, "type": "string"} }
	return &workflow.BuildRequest{
		Project: "p", ChainID: "R9", ChainName: "来源链", DebugMode: true,
		NodeIDs: []string{"N1__a", "N2__b", "N3__c"}, SubChainIDs: []string{"F1__s"},
		Connections: []workflow.ConnectionDef{{FromID: "N1__a", ToID: "N2__b", Type: "Success"}, {FromID: "N2__b", ToID: "F1__s", Type: "True"}},
		NodeParamOverrides: map[string]map[string]interface{}{
			"N1__a": {
				"uid":  map[string]any{"src": "entry", "value": "{{arguments.N1__a.uid}}", "type": "int64", "private": true},
				"size": fixed("20"),
			},
			"N2__b": {
				common.ParamInputDefsKey: fixed(`[{"key":"amount","type":"int64"}]`),
				"amount":                 map[string]any{"src": "upstream", "value": "{{steps.N1__a.responses.a}}", "type": "int64"},
			},
			"N3__c": {common.RootChainCallTargetKey: fixed("R2"), "nid": fixed("1")},
			"F1__s": {"x": fixed("y")},
		},
		NodeSwitchOverrides: map[string]string{"N1__a": "[responses.a] > 1", "F1__s": "[responses.ok]"},
		NodeNameOverrides:   map[string]string{"N1__a": "查本单"},
		RootResponses:       []workflow.RootResponseItem{{Key: "r", Value: "{{steps.N1__a.responses.a}}"}},
		ExecTimeoutSeconds:  60,
	}
}

// 组装出的 DSL 粘贴到另一条根链：内容不变，编排页的参数来源、私有标记能还原，ID 和名称沿用目标根链。
func TestAssembleFromDSL_RoundTrip(t *testing.T) {
	b, ctx := importTestBuilder(), context.Background()
	src, err := b.Assemble(ctx, importTestRequest())
	if err != nil {
		t.Fatal(err)
	}
	draft := &workflow.RootChainDef{Project: "p", ChainID: "R1", ChainKey: "k1", Name: "目标链", NodeMockOverrides: `{"N1__a":null}`}
	_, def, diffs, err := b.AssembleFromDSL(ctx, draft, src.DSLJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 0 {
		t.Errorf("diffs = %v", diffs)
	}
	want := strings.Replace(strings.Replace(src.DSLJSON, `"R9"`, `"R1"`, 1), "来源链", "目标链", 1)
	if !sameContent(def.DSLJSON, want) {
		t.Errorf("dsl changed:\n got %s\nwant %s", def.DSLJSON, want)
	}
	if def.ChainKey != "k1" || def.NodeIDs != src.NodeIDs || def.SubChainIDs != src.SubChainIDs || def.ConnectionsData != src.ConnectionsData || def.RootResponses != src.RootResponses {
		t.Errorf("def = %+v", def)
	}
	var got map[string]map[string]any
	if err := json.Unmarshal([]byte(def.NodeParamOverrides), &got); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]map[string]paramEntry{
		"N1__a": {"uid": {src: "entry", value: "{{arguments.N1__a.uid}}", private: true}, "size": {src: "fixed", value: "20"}},
		"N2__b": {"amount": {src: "upstream", value: "{{steps.N1__a.responses.a}}"}},
		"N3__c": {common.RootChainCallTargetKey: {src: "fixed", value: "R2"}, "nid": {src: "fixed", value: "1"}},
		"F1__s": {"x": {src: "fixed", value: "y"}},
	} {
		for key, w := range want {
			if e := paramEntryOf(got[id][key]); e != w {
				t.Errorf("%s.%s = %+v, want %+v", id, key, e, w)
			}
		}
	}
	if _, ok := got["N2__b"][common.ParamInputDefsKey]; !ok {
		t.Error("条件判断节点的参数定义没有还原")
	}
}

func TestAssembleFromDSL_Diffs(t *testing.T) {
	b, ctx := importTestBuilder(), context.Background()
	dsl := `{"metadata":{"nodes":[{"id":"N1__a","type":"custom/Other","configuration":{"arguments":[{"key":"gone","value":"1"}],"responses":[{"key":"a"}]}}]}}`
	draft := &workflow.RootChainDef{Project: "p", ChainID: "R1", RootResponses: `[{"key":"r"}]`}
	_, _, diffs, err := b.AssembleFromDSL(ctx, draft, dsl)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(diffs, "\n")
	for _, want := range []string{"类型 custom/Other", "参数 gone", "节点配置", "1 个返回值会被去掉"} {
		if !strings.Contains(all, want) {
			t.Errorf("diffs 缺少 %q：%s", want, all)
		}
	}
}

func TestAssembleFromDSL_Invalid(t *testing.T) {
	b := importTestBuilder()
	for name, c := range map[string]struct{ dsl, want string }{
		"不是 JSON":  {"{\n\"metadata\": {,}}", "第 2 行"},
		"不完整":      {`{"metadata":`, "JSON 格式不正确"},
		"空内容":      {"", "JSON 格式不正确"},
		"数组":       {`[]`, "不是根链 DSL"},
		"没有节点":     {`{"metadata":{"nodes":[]}}`, "没有节点"},
		"节点没有 id":  {`{"metadata":{"nodes":[{"type":"x"}]}}`, "第 1 个节点"},
		"节点重复":     {`{"metadata":{"nodes":[{"id":"N1"},{"id":"N1"}]}}`, "重复"},
		"连线不存在":    {`{"metadata":{"nodes":[{"id":"N1"}],"connections":[{"fromId":"N1","toId":"N9","type":"Success"}]}}`, "N9"},
		"节点和子链不存在": {`{"metadata":{"nodes":[{"id":"N8__a"},{"id":"F7__b","type":"custom/SubChainCall","configuration":{"ruleChainId":"q:F7"}}]}}`, "节点 N8、子链 F7"},
		"子链编号不一致":  {`{"metadata":{"nodes":[{"id":"F1__b","type":"custom/SubChainCall","configuration":{"ruleChainId":"q:F7"}}]}}`, "不一致"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, err := b.AssembleFromDSL(context.Background(), &workflow.RootChainDef{Project: "p", ChainID: "R1"}, c.dsl)
			if !errors.Is(err, workflow.ErrInvalidDSL) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
}
