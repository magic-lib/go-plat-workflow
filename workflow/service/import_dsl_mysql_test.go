package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// TestImportDraftDSLMySQL 在真实 MySQL 上验证：粘贴 DSL 时旧草稿存为编辑中的新版本且不影响生效版本，草稿换成粘贴的内容；失败时两边都不变。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN（只能指向 test 库）后运行，测试数据用独立项目名，结束后按项目物理删除。
func TestImportDraftDSLMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 粘贴 DSL 测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	const project = "__import_dsl_test__"
	ctx := context.Background()
	s, err := NewWorkflowService(db)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := func() {
		for _, m := range []any{&models.RootChainReleaseModel{}, &models.RootChainModel{}, &models.NodeModel{}} {
			if err := db.Unscoped().Where("project = ?", project).Delete(m).Error; err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	}
	cleanup()
	defer cleanup()

	node := &workflow.NodeDef{Project: project, Name: "过滤", Type: "jsFilter", Configuration: []byte(`{"jsScript":"return true;"}`), Status: models.NodeStatusEnabled}
	if err := s.nodeRepo.Create(ctx, node); err != nil {
		t.Fatal(err)
	}
	dsl := func(inst string) string {
		return `{"metadata":{"nodes":[{"id":"` + node.NodeID + "__" + inst + `","type":"jsFilter","name":"过滤","configuration":{"jsScript":"return true;"}}]}}`
	}
	root, err := s.CreateRootChain(ctx, project, "import_dsl_test", "测试链", "", int(models.NodeStatusEnabled))
	if err != nil {
		t.Fatal(err)
	}
	importDSL := func(inst, wantArchived, wantSame string) {
		t.Helper()
		r, err := s.ImportDraftDSL(ctx, project, root.ChainID, dsl(inst), false)
		if err != nil {
			t.Fatal(err)
		}
		if r.ArchivedVersion != wantArchived || r.SameVersion != wantSame {
			t.Errorf("粘贴 %s 后存档 = %q、相同版本 = %q，应为 %q、%q", inst, r.ArchivedVersion, r.SameVersion, wantArchived, wantSame)
		}
		draft, err := s.rootChainRepo.GetByProjectID(ctx, project, root.ChainID)
		if err != nil {
			t.Fatal(err)
		}
		if draft.NodeIDs != node.NodeID+"__"+inst || draft.Name != "测试链" || draft.ChainKey != root.ChainKey {
			t.Errorf("草稿 = %s %s %s", draft.NodeIDs, draft.Name, draft.ChainKey)
		}
	}

	importDSL("a", "", "") // 空草稿不存档
	if rel, err := s.PublishRootChain(ctx, project, root.ChainID); err != nil || !rel.IsCurrent {
		t.Fatalf("publish: %+v, %v", rel, err)
	}
	importDSL("b", "", "1") // 旧草稿就是 v1，不重复存档
	importDSL("c", "2", "")

	v2, err := s.releaseRepo.GetByVersion(ctx, project, root.ChainID, "2")
	if err != nil {
		t.Fatal(err)
	}
	if v2.Name != "测试链（草稿）" || !v2.IsEditing || v2.IsCurrent || v2.NodeIDs != node.NodeID+"__b" {
		t.Errorf("v2 = %s editing=%v current=%v nodes=%s", v2.Name, v2.IsEditing, v2.IsCurrent, v2.NodeIDs)
	}
	if cur, err := s.releaseRepo.GetCurrent(ctx, project, root.ChainID); err != nil || cur.Version != "1" {
		t.Errorf("生效版本 = %+v, %v，应为 1", cur, err)
	}

	for _, c := range []struct {
		dsl  string
		want error
	}{
		{"{", workflow.ErrInvalidDSL},
		{dsl("c"), workflow.ErrInvalidDSL}, // 和当前草稿一样
		{strings.Replace(dsl("c"), "return true;", "return false;", 1), workflow.ErrInvalidDSL}, // 只改了节点定义里的内容，不会采用
		{strings.Replace(dsl("d"), "return true;", "return false;", 1), workflow.ErrDSLNeedConfirm},
	} {
		if _, err := s.ImportDraftDSL(ctx, project, root.ChainID, c.dsl, false); !errors.Is(err, c.want) {
			t.Errorf("err = %v, want %v", err, c.want)
		}
	}
	// 草稿写不进去时，存档要一起回滚
	if err := db.Callback().Update().Before("gorm:update").Register("fail_draft", func(tx *gorm.DB) {
		if tx.Statement.Table == (models.RootChainModel{}).TableName() {
			_ = tx.AddError(errors.New("boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportDraftDSL(ctx, project, root.ChainID, dsl("e"), false); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v, want boom", err)
	}
	if err := db.Callback().Update().Remove("fail_draft"); err != nil {
		t.Fatal(err)
	}
	if used, err := s.releaseRepo.UsedVersions(ctx, project, root.ChainID); err != nil || len(used) != 2 {
		t.Errorf("失败后版本 = %v, %v，应只有 1、2", used, err)
	}
}
