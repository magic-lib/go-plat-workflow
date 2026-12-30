package repo

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// 直接修改发布版本的 SQL 必须带上未生效、未稳定和 published_at 乐观锁条件；没更新到记录时返回 ErrReleaseLocked。
func TestUpdateContentGuards(t *testing.T) {
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: "u:p@tcp(127.0.0.1:1)/x", SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	if err := db.Callback().Update().After("gorm:update").Register("capture", func(tx *gorm.DB) {
		sql = tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...)
	}); err != nil {
		t.Fatal(err)
	}
	base := &workflow.RootChainReleaseDef{Project: "p", ChainID: "R1", Version: "30.1", PublishedAt: time.Now()}
	err = NewRootChainReleaseRepo(db).UpdateContent(context.Background(), base, &workflow.RootChainReleaseDef{DSLJSON: "{}"})
	if !errors.Is(err, workflow.ErrReleaseLocked) || !strings.Contains(err.Error(), "v30.1 ") {
		t.Errorf("err = %v", err)
	}
	_, where, _ := strings.Cut(sql, " WHERE ")
	for _, want := range []string{"project = 'p'", "chain_id = 'R1'", "version = '30.1'", "published_at = ", "is_current = false", "is_stable = false", "`deleted_at` IS NULL"} {
		if !strings.Contains(where, want) {
			t.Errorf("WHERE 缺少 %q: %s", want, where)
		}
	}
	if set, _, _ := strings.Cut(sql, " WHERE "); !strings.Contains(set, "`is_editing`=true") {
		t.Errorf("保存后应置为编辑中: %s", set)
	}

	// 编辑中的版本不能标记稳定；只有编辑中的版本能重新发布（设为生效走事务，见 TestEditingReleaseMySQL）
	r, ctx := NewRootChainReleaseRepo(db), context.Background()
	for name, c := range map[string]struct {
		run  func() error
		want string
	}{
		"SetStable":     {func() error { return r.SetStable(ctx, "p", "R1", "30.1", true, "") }, "is_editing = false"},
		"FinishEditing": {func() error { return r.FinishEditing(ctx, "p", "R1", "30.1", time.Now()) }, "is_editing = true"},
	} {
		sql = ""
		_ = c.run()
		if _, where, _ := strings.Cut(sql, " WHERE "); !strings.Contains(where, c.want) {
			t.Errorf("%s: WHERE 缺少 %q: %s", name, c.want, sql)
		}
	}
}

// 先彻底删除未生效、未稳定、不在编辑中的版本，再对剩下的做逻辑删除；彻底删除的条件少一个都会误删数据。
func TestDeleteReleasesSQL(t *testing.T) {
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: "u:p@tcp(127.0.0.1:1)/x", SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Query().After("gorm:query").Register("used", func(tx *gorm.DB) {
		*tx.Statement.Dest.(*[]string) = []string{"2", "3", "30", "30.1", "30.2", "31"}
	}); err != nil {
		t.Fatal(err)
	}
	var sqls []string
	if err := db.Callback().Delete().After("gorm:delete").Register("capture", func(tx *gorm.DB) {
		sqls = append(sqls, tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...))
	}); err != nil {
		t.Fatal(err)
	}
	if err := deleteReleases(db, "p", "R1", []string{"2", "30.1", "31"}); err != nil {
		t.Fatal(err)
	}
	if len(sqls) != 2 || !strings.HasPrefix(sqls[0], "DELETE FROM") || !strings.HasPrefix(sqls[1], "UPDATE") {
		t.Fatalf("应先物理删除再逻辑删除: %q", sqls)
	}
	for i, wants := range [][]string{
		{"project = 'p'", "chain_id = 'R1'", "version IN ('2','30.1')", "is_current = false", "is_stable = false", "is_editing = false"},
		{"SET `deleted_at`=", "project = 'p'", "chain_id = 'R1'", "version IN ('2','30.1','31')", "`deleted_at` IS NULL"},
	} {
		for _, want := range wants {
			if !strings.Contains(sqls[i], want) {
				t.Errorf("SQL 缺少 %q: %s", want, sqls[i])
			}
		}
	}
}

// TestEditingReleaseMySQL 在真实 MySQL 上验证：保存后为编辑中，不能设为生效或标记稳定，原生效版本不受影响；发布后可以。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN（只能指向 test 库）后运行，测试数据用独立项目名，结束后按项目物理删除。
func TestEditingReleaseMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 编辑状态测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	const project, chainID = "__release_editing_test__", "R_TEST"
	cleanup := func() {
		if err := db.Unscoped().Where("project = ?", project).Delete(&models.RootChainReleaseModel{}).Error; err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}
	cleanup()
	defer cleanup()

	r, ctx := NewRootChainReleaseRepo(db), context.Background()
	now := time.Now().Truncate(time.Millisecond)
	for _, v := range []string{"1", "2"} {
		if err := r.Create(ctx, &workflow.RootChainReleaseDef{Project: project, ChainID: chainID, Version: v, Name: "t", DSLJSON: "{}", IsCurrent: v == "2", PublishedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(v string) *workflow.RootChainReleaseDef {
		def, err := r.GetByVersion(ctx, project, chainID, v)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}
	edited := *get("1")
	edited.PublishedAt = now.Add(time.Second)
	if err := r.UpdateContent(ctx, get("1"), &edited); err != nil {
		t.Fatal(err)
	}
	if !get("1").IsEditing {
		t.Error("保存后应为编辑中")
	}
	if err := r.SetCurrent(ctx, project, chainID, "1"); !errors.Is(err, workflow.ErrReleaseLocked) {
		t.Errorf("SetCurrent err = %v", err)
	}
	if !get("2").IsCurrent {
		t.Error("设为生效被拒绝后，原生效版本应保持不变")
	}
	if err := r.SetStable(ctx, project, chainID, "1", true, ""); !errors.Is(err, workflow.ErrReleaseLocked) {
		t.Errorf("SetStable err = %v", err)
	}
	if err := r.SetCurrent(ctx, project, chainID, "9"); !errors.Is(err, workflow.ErrReleaseNotFound) {
		t.Errorf("版本不存在 err = %v", err)
	}
	if err := r.FinishEditing(ctx, project, chainID, "1", now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := r.FinishEditing(ctx, project, chainID, "1", now); !errors.Is(err, workflow.ErrReleaseLocked) {
		t.Errorf("重复发布 err = %v", err)
	}
	if err := r.SetCurrent(ctx, project, chainID, "1"); err != nil || !get("1").IsCurrent {
		t.Errorf("发布后设为生效 err = %v", err)
	}
}

// TestDeleteCurrentReleaseMySQL 在真实 MySQL 上验证：生效版本要等其他版本都删完才能删，它的上级版本不算
// （上级要等子版本删完才能删，算进去会互相卡住）。默认跳过，运行方式同 TestEditingReleaseMySQL。
func TestDeleteCurrentReleaseMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 删除生效版本测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	const project, chainID = "__release_del_current_test__", "R_TEST"
	cleanup := func() {
		if err := db.Unscoped().Where("project = ?", project).Delete(&models.RootChainReleaseModel{}).Error; err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}
	cleanup()
	defer cleanup()

	r, ctx := NewRootChainReleaseRepo(db), context.Background()
	for _, v := range []string{"2", "19", "20", "20.1", "20.1.2", "20.2", "21"} {
		if err := r.Create(ctx, &workflow.RootChainReleaseDef{Project: project, ChainID: chainID, Version: v, Name: "t", DSLJSON: "{}", IsCurrent: v == "20.1", PublishedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"2", "19", "21", "20.2", "20.1.2"} {
		if err := r.DeleteByVersion(ctx, project, chainID, "20.1"); !errors.Is(err, workflow.ErrReleaseInUse) {
			t.Fatalf("v%s 还在时删除生效版本 err = %v", v, err)
		}
		if err := r.DeleteByVersion(ctx, project, chainID, v); err != nil {
			t.Fatalf("delete v%s: %v", v, err)
		}
	}
	for _, v := range []string{"20.1", "20"} {
		if err := r.DeleteByVersion(ctx, project, chainID, v); err != nil {
			t.Errorf("delete v%s: %v", v, err)
		}
	}
}
