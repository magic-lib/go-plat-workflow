package repo

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// TestDeleteByVersionsMySQL 在真实 MySQL 上验证批量删除发布版本：含稳定 / 生效 / 不存在的版本时整批不删，其余正常删除。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN（只能指向 test 库）后运行，测试数据用独立项目名，结束后按项目物理删除。
func TestDeleteByVersionsMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 批量删除测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	const project, chainID = "__release_batch_del_test__", "R_TEST"
	cleanup := func() {
		if err := db.Unscoped().Where("project = ?", project).Delete(&models.RootChainReleaseModel{}).Error; err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}
	cleanup()
	defer cleanup()

	ctx := context.Background()
	// v1 稳定、v2 历史、v3 历史、v4 当前生效
	rows := []models.RootChainReleaseModel{
		{Project: project, ChainID: chainID, Name: "t", Version: "1", IsStable: true},
		{Project: project, ChainID: chainID, Name: "t", Version: "2"},
		{Project: project, ChainID: chainID, Name: "t", Version: "3"},
		{Project: project, ChainID: chainID, Name: "t", Version: "4", IsCurrent: true},
	}
	for i := range rows {
		rows[i].DSLJSON = "{}"
		rows[i].PublishedAt = time.Now()
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("seed v%s: %v", rows[i].Version, err)
		}
	}
	r := NewRootChainReleaseRepo(db)
	count := func() int64 {
		var n int64
		db.Model(&models.RootChainReleaseModel{}).Where("project = ?", project).Count(&n)
		return n
	}

	cases := []struct {
		versions []string
		want     error
	}{
		{[]string{"2", "1"}, workflow.ErrReleaseStable},
		{[]string{"2", "4"}, workflow.ErrReleaseInUse},
		{[]string{"2", "99"}, workflow.ErrReleaseNotFound},
	}
	for _, c := range cases {
		if err := r.DeleteByVersions(ctx, project, chainID, c.versions); !errors.Is(err, c.want) {
			t.Fatalf("DeleteByVersions(%v) err = %v, want %v", c.versions, err, c.want)
		}
		if n := count(); n != 4 {
			t.Fatalf("DeleteByVersions(%v) should delete nothing, left %d", c.versions, n)
		}
	}
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"2", "3"}); err != nil {
		t.Fatalf("DeleteByVersions(2,3): %v", err)
	}
	if n := count(); n != 2 {
		t.Fatalf("after delete left %d, want 2", n)
	}

	// 历史版本彻底删除；编辑中、生效的版本只置 deleted_at。先取消 v1 的稳定标记，它也变成普通历史版本
	if err := db.Create(&models.RootChainReleaseModel{Project: project, ChainID: chainID, Name: "t", Version: "5", IsEditing: true, DSLJSON: "{}", PublishedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.SetStable(ctx, project, chainID, "1", false, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"1", "5"}); err != nil {
		t.Fatalf("DeleteByVersions(1,5): %v", err)
	}
	if err := r.DeleteByVersion(ctx, project, chainID, "4"); err != nil {
		t.Fatalf("DeleteByVersion(4): %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("全部删除后还能查到 %d 条", n)
	}
	var kept []string
	if err := db.Unscoped().Model(&models.RootChainReleaseModel{}).Where("project = ?", project).Order("version").Pluck("version", &kept).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, []string{"4", "5"}) { // v4 生效、v5 编辑中
		t.Fatalf("库里还保留的版本 = %v, want [4 5]", kept)
	}
}

// TestReleaseVersionNotReusedMySQL 在真实 MySQL 上验证：各级版本彻底删除后版本号都不重用；还有子版本时不能删上级。
// 默认跳过，运行方式同 TestDeleteByVersionsMySQL。
func TestReleaseVersionNotReusedMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 版本号不重用测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	const project, chainID = "__release_no_reuse_test__", "R_REUSE_TEST"
	cleanup := func() {
		for _, m := range []any{&models.RootChainReleaseModel{}, &models.RootChainModel{}} {
			if err := db.Unscoped().Where("project = ?", project).Delete(m).Error; err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	}
	cleanup()
	defer cleanup()

	r, ctx := NewRootChainReleaseRepo(db), context.Background()
	if err := db.Create(&models.RootChainModel{Project: project, ChainID: chainID, ChainKey: chainID, Name: "t", DSLJSON: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"19", "20", "20.1", "20.3", "20.3.1", "20.3.2", "21"} {
		if err := r.Create(ctx, &workflow.RootChainReleaseDef{Project: project, ChainID: chainID, Version: v, Name: "t", DSLJSON: "{}", PublishedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	// 期望的下一个版本号：主版本、编辑 v20、编辑 v20.3
	check := func(step, main, sub, subSub string) {
		t.Helper()
		used, err := r.UsedVersions(ctx, project, chainID)
		if err != nil {
			t.Fatal(err)
		}
		gotSub, err1 := workflow.NextSubReleaseVersion("20", used)
		gotSubSub, err2 := workflow.NextSubReleaseVersion("20.3", used)
		if got := workflow.NextMainReleaseVersion(used); got != main || gotSub != sub || gotSubSub != subSub || err1 != nil || err2 != nil {
			t.Fatalf("%s: 下一个版本号 = %s, %s, %s (%v, %v), want %s, %s, %s", step, got, gotSub, gotSubSub, err1, err2, main, sub, subSub)
		}
	}
	check("删除前", "22", "20.4", "20.3.3")

	if err := r.DeleteByVersion(ctx, project, chainID, "20.3"); !errors.Is(err, workflow.ErrReleaseHasChildren) {
		t.Fatalf("还有子版本时单条删除上级 err = %v", err)
	}
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"20.3", "20.3.1"}); !errors.Is(err, workflow.ErrReleaseHasChildren) {
		t.Fatalf("子版本没选全时批量删除上级 err = %v", err)
	}
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"20.3.2", "21"}); err != nil {
		t.Fatal(err)
	}
	check("删除最大的主版本和三级版本", "22", "20.4", "20.3.3")
	// 再删更小的版本号，计数不能变小
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"20.3.1", "19"}); err != nil {
		t.Fatal(err)
	}
	check("再删更小的版本", "22", "20.4", "20.3.3")
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"20.1", "20.3"}); err != nil {
		t.Fatal(err)
	}
	check("删除上级 v20.3 后", "22", "20.4", "20.3.1")

	// 子版本和上级可以一起删；主版本号仍不重用，库里不留任何记录
	if err := r.Create(ctx, &workflow.RootChainReleaseDef{Project: project, ChainID: chainID, Version: "20.4", Name: "t", DSLJSON: "{}", PublishedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"20", "20.4"}); err != nil {
		t.Fatal(err)
	}
	used, err := r.UsedVersions(ctx, project, chainID)
	if err != nil || !slices.Equal(used, []string{"21"}) {
		t.Fatalf("全部删除后 used = %v, %v, want [21]", used, err)
	}
}
