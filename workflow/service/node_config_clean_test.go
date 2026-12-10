package service

import (
	"encoding/json"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

const staleActivityCfg = `{"arguments":[{"key":"mobile"}],"activities":[{"act_namespace":"ns","act_name":"top"}],"node_config":{"switch_condition":"[responses.ok]","act_namespace":"ns","act_name":"single","stages":[[{"act_namespace":"ns","act_name":"stage"}]],"activities":[[{"id":"A1__x","act_namespace":"ns","act_name":"act"}]]}}`

// 改成非 Activity 类型保存时，Activity 专用字段全部清掉，其他字段保留。
func TestStripNonActivityNodeConfig_RemovesStaleActivities(t *testing.T) {
	def := &workflow.NodeDef{NodeID: "N1", Type: "end", Configuration: json.RawMessage(staleActivityCfg)}
	if err := stripNonActivityNodeConfig(def); err != nil {
		t.Fatalf("strip: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(def.Configuration, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := cfg["activities"]; ok {
		t.Errorf("top-level activities should be removed: %s", def.Configuration)
	}
	nc, _ := cfg["node_config"].(map[string]any)
	for _, k := range []string{"activities", "stages", "act_namespace", "act_name"} {
		if _, ok := nc[k]; ok {
			t.Errorf("node_config.%s should be removed: %s", k, def.Configuration)
		}
	}
	if nc["switch_condition"] != "[responses.ok]" {
		t.Errorf("switch_condition should be kept: %s", def.Configuration)
	}
	if _, ok := cfg["arguments"]; !ok {
		t.Errorf("arguments should be kept: %s", def.Configuration)
	}
	if refs := nodeActivityRefs(def.Configuration); len(refs) != 0 {
		t.Errorf("no activity refs should remain, got %v", refs)
	}
}

// Activity 类型节点保存时配置原样不动；非 Activity 类型没有可删字段时也不改写。
func TestStripNonActivityNodeConfig_KeepsActivityAndCleanConfig(t *testing.T) {
	for _, typ := range []string{"custom/Activity", "activity"} {
		def := &workflow.NodeDef{Type: typ, Configuration: json.RawMessage(staleActivityCfg)}
		if err := stripNonActivityNodeConfig(def); err != nil {
			t.Fatalf("strip %s: %v", typ, err)
		}
		if string(def.Configuration) != staleActivityCfg {
			t.Errorf("%s config should be unchanged, got %s", typ, def.Configuration)
		}
	}
	clean := `{"node_config":{"switch_condition":""}}`
	def := &workflow.NodeDef{Type: "custom/CondSwitch", Configuration: json.RawMessage(clean)}
	if err := stripNonActivityNodeConfig(def); err != nil {
		t.Fatalf("strip clean: %v", err)
	}
	if string(def.Configuration) != clean {
		t.Errorf("clean config should not be rewritten, got %s", def.Configuration)
	}
}

// 「引用 Nodes」只统计 Activity 类型节点：其他类型配置里残留的 activities 不算引用。
func TestNodeDefActivityRefs_OnlyActivityType(t *testing.T) {
	cfg := json.RawMessage(`{"node_config":{"activities":[[{"act_namespace":"ns","act_name":"act"}]]}}`)
	if refs := nodeDefActivityRefs(&workflow.NodeDef{Type: "custom/Activity", Configuration: cfg}); len(refs) != 1 || refs[0] != [2]string{"ns", "act"} {
		t.Errorf("activity node should reference ns/act, got %v", refs)
	}
	if refs := nodeDefActivityRefs(&workflow.NodeDef{Type: "end", Configuration: cfg}); len(refs) != 0 {
		t.Errorf("end node with stale activities should not count, got %v", refs)
	}
	if refs := nodeDefActivityRefs(nil); refs != nil {
		t.Errorf("nil node should return nil, got %v", refs)
	}
}
