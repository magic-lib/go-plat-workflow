package builder

import (
	"encoding/json"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/rulego/rulego/api/types"
)

func TestBuildRuleNodes_ParamInputDefs(t *testing.T) {
	b := &DSLBuilder{}
	defs := map[string]*workflow.NodeDef{
		"N000010": {NodeID: "N000010", Name: "参数输入节点", Type: common.ParamInputNodeTypeName},
	}
	inputDefs := `[{"key":"uid","label":"用户ID","type":"int64","value":"0"},{"key":" ","type":"string"},{"key":"uid","type":"string"},{"key":"name","description":"姓名"}]`
	overrides := map[string]map[string]interface{}{
		"N000010__abc": {
			common.ParamInputDefsKey: map[string]any{"src": "fixed", "value": inputDefs},
			"uid":                    map[string]any{"src": "entry", "value": "{{arguments.uid}}", "type": "int64"},
		},
	}
	nodes := b.buildRuleNodes([]instanceRef{{baseId: "N000010", instanceId: "N000010__abc"}}, defs, overrides, nil, nil)
	if len(nodes) != 1 {
		t.Fatalf("nodes=%d", len(nodes))
	}
	cfg := nodes[0].Configuration
	got, _ := json.Marshal(cfg[common.ParamInputConfigKey])
	if string(got) != `[{"key":"uid","label":"用户ID","type":"int64","value":"0"},{"key":"name","label":"姓名"}]` {
		t.Fatalf("input_params=%s", got)
	}
	raw, _ := json.Marshal(cfg["arguments"])
	var args []map[string]any
	_ = json.Unmarshal(raw, &args)
	if len(args) != 1 || args[0]["key"] != "uid" || args[0]["type"] != "int64" {
		t.Fatalf("arguments=%s", raw)
	}
	labels := map[string]string{}
	_ = json.Unmarshal([]byte(nodes[0].AdditionalInfo["node_param_labels"].(string)), &labels)
	if labels["uid"] != "用户ID" || labels["name"] != "姓名" {
		t.Fatalf("labels=%v", labels)
	}
}

func TestCollectAllInputArguments_ParamInputDefault(t *testing.T) {
	rc := &types.RuleChain{}
	dsl := `{"ruleChain":{"id":"R1"},"metadata":{"nodes":[
	  {"id":"N1__a","type":"custom/ParamInput","configuration":{
	    "input_params":[{"key":"uid","value":"100"},{"key":"name"}],
	    "arguments":[{"key":"uid","value":"{{arguments.uid}}"},{"key":"name","value":"{{arguments.name}}"}]}},
	  {"id":"N2__b","type":"custom/Activity","configuration":{"arguments":[{"key":"x","value":"{{arguments.x}}"}]}}
	]}}`
	if err := json.Unmarshal([]byte(dsl), rc); err != nil {
		t.Fatal(err)
	}
	got := CollectRequiredInputArguments(rc.Metadata.Nodes)
	if len(got) != 2 || got[0] != "name" || got[1] != "x" {
		t.Fatalf("required got %v", got)
	}
	all := CollectAllInputArguments(rc.Metadata.Nodes)
	if len(all) != 3 || all[0] != "uid" {
		t.Fatalf("all got %v", all)
	}
}

func TestCollectInputArgumentTypes(t *testing.T) {
	rc := &types.RuleChain{}
	dsl := `{"ruleChain":{"id":"F1"},"metadata":{"nodes":[
	  {"id":"N1__a","type":"custom/ParamInput","configuration":{
	    "input_params":[{"key":"cash_in","value":"100"},{"key":"flag","value":"true"},{"key":"open"}],
	    "arguments":[
	      {"key":"cash_in","type":"int64","value":"{{arguments.cash_in}}"},
	      {"key":"flag","type":"bool","value":"{{arguments.flag}}"},
	      {"key":"open","type":"bool","value":"{{arguments.open}}"}]}},
	  {"id":"N2__b","type":"custom/Activity","configuration":{"arguments":[
	      {"key":"amount","type":"int64","value":" {{arguments.cash_in}} "},
	      {"key":"m1","type":"int64","value":"{{arguments.mixed}}"},
	      {"key":"m2","type":"string","value":"{{arguments.mixed}}"},
	      {"key":"m3","type":"int64","value":"{{arguments.mixed}}"},
	      {"key":"text","type":"int64","value":"a-{{arguments.joined}}"},
	      {"key":"two","type":"int64","value":"{{arguments.p}}{{arguments.q}}"},
	      {"key":"calc","type":"formula","value":"{{arguments.calc}}"},
	      {"key":"none","value":"{{arguments.none}}"},
	      {"key":"mobile","type":"string","value":"{{arguments.N1__a.mobile}}"},
	      {"key":"fixed","type":"int64","value":1}]}}
	]}}`
	if err := json.Unmarshal([]byte(dsl), rc); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(CollectInputArgumentTypes(rc.Metadata.Nodes))
	want := `{"N1__a.mobile":"string","cash_in":"int64","open":"bool"}`
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

// 入参定义与返回值定义同格式：显示名取第一个有值的节点参数显示名，类型不一致或只在文本里引用的按 string
func TestCollectInputArgumentDefs(t *testing.T) {
	rc := &types.RuleChain{}
	dsl := `{"ruleChain":{"id":"R1"},"metadata":{"nodes":[
	  {"id":"N1__a","type":"custom/Activity","configuration":{"arguments":[
	      {"key":"member_id","type":"int64","value":"{{arguments.member_id}}"},
	      {"key":"cash","type":"int64","value":"{{arguments.cash_in}}"}]}},
	  {"id":"N2__b","type":"custom/Activity","additionalInfo":{"node_param_labels":"{\"uid\":\"用户ID\",\"cash_in\":\"门槛\",\"text\":\"文本\"}"},
	    "configuration":{"arguments":[
	      {"key":"uid","type":"int64","value":"{{arguments.member_id}}"},
	      {"key":"cash_in","type":"string","value":"{{arguments.cash_in}}"},
	      {"key":"text","type":"int64","value":"a-{{arguments.joined}}"}]}},
	  {"id":"N3__c","type":"custom/Activity","additionalInfo":{"node_param_labels":"{\"m\":\"会员\"}"},
	    "configuration":{"arguments":[{"key":"m","type":"int64","value":"{{arguments.member_id}}"}]}}
	]}}`
	if err := json.Unmarshal([]byte(dsl), rc); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(CollectInputArgumentDefs(rc.Metadata.Nodes))
	want := `[{"key":"member_id","label":"用户ID","type":"int64"},{"key":"cash_in","label":"门槛","type":"string"},{"key":"joined","label":"joined","type":"string"}]`
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if got, _ := json.Marshal(CollectInputArgumentDefs(nil)); string(got) != "[]" {
		t.Fatalf("empty got %s", got)
	}
}
