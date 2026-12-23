package repo

import (
	"context"
	"errors"
	"os"
	"testing"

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
}
