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
	used, err := r.UsedVersions(ctx, project, chainID)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(used)
	// v4 生效、v5 编辑中且版本号最大
	if !slices.Equal(used, []string{"4", "5"}) {
		t.Fatalf("库里还保留的版本 = %v, want [4 5]", used)
	}

	// 普通历史版本里版本号最大的只做逻辑删除，删完后新版本号不重用；批量和单条都一样
	for _, v := range []string{"6", "7", "8"} {
		if err := db.Create(&models.RootChainReleaseModel{Project: project, ChainID: chainID, Name: "t", Version: v, DSLJSON: "{}", PublishedAt: time.Now()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := r.DeleteByVersion(ctx, project, chainID, "8"); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteByVersions(ctx, project, chainID, []string{"6", "7"}); err != nil {
		t.Fatal(err)
	}
	if used, err = r.UsedVersions(ctx, project, chainID); err != nil {
		t.Fatal(err)
	}
	slices.Sort(used)
	if !slices.Equal(used, []string{"4", "5", "8"}) {
		t.Fatalf("库里还保留的版本 = %v, want [4 5 8]", used)
	}
	if next := workflow.NextMainReleaseVersion(used); next != "9" {
		t.Fatalf("新版本号 = %s, want 9", next)
	}
}
