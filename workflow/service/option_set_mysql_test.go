package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// TestOptionSetMySQL 用真实 MySQL 走一遍公共可选值的新增、引用、修改、删除。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN 后运行，测试数据用独立项目名，结束后按项目物理删除。
func TestOptionSetMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("WF_IDSEQ_TEST_DSN 未设置")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewWorkflowService(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, project := context.Background(), fmt.Sprintf("opt_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		for _, table := range []string{"wf_option_sets", "wf_activities", "wf_nodes", "wf_root_chains"} {
			if err := db.Exec("DELETE FROM "+table+" WHERE project IN ?", []string{project, project + "_b"}).Error; err != nil {
				t.Errorf("清理 %s: %v", table, err)
			}
		}
	})
	set := func(version int, options ...string) *workflow.OptionSetDef {
		return &workflow.OptionSetDef{Project: project, Key: "audit_remark", Name: "信审备注", Remark: "说明", Version: version, Options: options}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.CreateOptionSet(ctx, set(0, "A", "B")))
	if err := s.CreateOptionSet(ctx, set(0, "A")); !errors.Is(err, workflow.ErrOptionSetInvalid) {
		t.Fatalf("重复 key: %v", err)
	}

	// 按项目隔离：别的项目看不到，也可以建同名 key，互不影响
	other := set(0, "其他项目")
	other.Project = project + "_b"
	if sets, err := s.ListOptionSets(ctx, other.Project); err != nil || len(sets) != 0 {
		t.Fatalf("别的项目应看不到: %v, %v", sets, err)
	}
	must(s.CreateOptionSet(ctx, other))

	act := &workflow.ActivityDef{Project: project, Name: "转组", ActNamespace: "credit", ActName: "AUDIT", Status: 1,
		Arguments: json.RawMessage(`[{"key":"remark","options_ref":"nope"}]`)}
	if err := s.CreateActivity(ctx, act); !errors.Is(err, workflow.ErrOptionSetNotFound) {
		t.Fatalf("引用不存在的公共可选值: %v", err)
	}
	act.Arguments = json.RawMessage(`[{"key":"remark","options_ref":"audit_remark"}]`)
	must(s.CreateActivity(ctx, act))
	acts, err := s.ListActivities(ctx, project, "", "", true)
	must(err)
	if got := acts[0].ParamOptions["remark"]; !reflect.DeepEqual(got, []string{"A", "B"}) {
		t.Fatalf("param_options = %v", got)
	}

	must(s.nodeRepo.Create(ctx, &workflow.NodeDef{Project: project, NodeID: "N1", Name: "n", Type: "custom/Activity", Status: 1,
		Configuration: json.RawMessage(`{"node_config":{"activities":[[{"act_namespace":"credit","act_name":"AUDIT","arguments":[{"key":"remark","value":"{{arguments.remark}}"}]}]]}}`)}))
	must(s.rootChainRepo.Create(ctx, &workflow.RootChainDef{Project: project, ChainID: "R1", ChainKey: "r1", Name: "根链", Status: 1,
		DSLJSON: "{}", NodeIDs: "N1__a", NodeParamOverrides: `{"N1__a":{"remark":{"src":"fixed","value":"A"}}}`}))

	// 新增值不提示，所有引用立即生效
	must(s.UpdateOptionSet(ctx, set(1, "A", "B", "C"), false))
	check := func(value string) error {
		return s.checkParamOptions(ctx, project, []string{"N1__a"}, map[string]map[string]any{"N1__a": {"remark": value}},
			func() (string, error) { return "", nil })
	}
	must(check("C"))
	if err := check("X"); !errors.Is(err, workflow.ErrParamValueNotInOptions) {
		t.Fatalf("不在列表里的值: %v", err)
	}
	// 版本号过期
	if err := s.UpdateOptionSet(ctx, set(1, "A", "B"), true); !errors.Is(err, workflow.ErrOptionSetConflict) {
		t.Fatalf("版本冲突: %v", err)
	}
	// 去掉仍在用的值要先确认
	err = s.UpdateOptionSet(ctx, set(2, "B", "C"), false)
	if !errors.Is(err, workflow.ErrOptionSetValueInUse) || !strings.Contains(err.Error(), "根链（草稿）：「A」1 处") {
		t.Fatalf("去掉在用的值: %v", err)
	}
	must(s.UpdateOptionSet(ctx, set(2, "B", "C"), true))

	sets, err := s.ListOptionSets(ctx, project)
	must(err)
	if len(sets) != 1 || !reflect.DeepEqual(sets[0].Options, []string{"B", "C"}) || sets[0].Version != 3 || len(sets[0].Refs) != 1 || sets[0].Refs[0].ParamKey != "remark" {
		t.Fatalf("sets = %+v", sets[0])
	}
	if err := s.DeleteOptionSet(ctx, project, "audit_remark"); !errors.Is(err, workflow.ErrOptionSetReferenced) {
		t.Fatalf("删除被引用的: %v", err)
	}
	must(s.DeleteActivity(ctx, project, act.ActivityID, true))
	must(s.DeleteOptionSet(ctx, project, "audit_remark"))
	if sets, err := s.ListOptionSets(ctx, other.Project); err != nil || len(sets) != 1 || sets[0].Options[0] != "其他项目" {
		t.Fatalf("别的项目不应受影响: %v, %v", sets, err)
	}
	if err := s.DeleteOptionSet(ctx, project, "audit_remark"); !errors.Is(err, workflow.ErrOptionSetNotFound) {
		t.Fatalf("重复删除: %v", err)
	}
}
