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

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// TestDeleteRootChainMySQL 在真实 MySQL 上验证：删除根链时一起彻底删除它已逻辑删除的发布记录，不影响未删除的和别的根链。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN（只能指向 test 库）后运行，测试数据用独立项目名，结束后按项目物理删除。
func TestDeleteRootChainMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 删除根链测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	const project = "__root_chain_del_test__"
	cleanup := func() {
		for _, m := range []any{&models.RootChainReleaseModel{}, &models.RootChainModel{}} {
			if err := db.Unscoped().Where("project = ?", project).Delete(m).Error; err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	}
	cleanup()
	defer cleanup()

	ctx, releases, chains := context.Background(), NewRootChainReleaseRepo(db), NewRootChainRepo(db)
	deleted := gorm.DeletedAt{Time: time.Now(), Valid: true}
	for _, chainID := range []string{"R_DEL", "R_KEEP"} {
		if err := db.Create(&models.RootChainModel{Project: project, ChainID: chainID, ChainKey: chainID, Name: "t", DSLJSON: "{}"}).Error; err != nil {
			t.Fatal(err)
		}
		for v, at := range map[string]gorm.DeletedAt{"1": deleted, "2": deleted, "3": {}} {
			if err := db.Create(&models.RootChainReleaseModel{Project: project, ChainID: chainID, Name: "t", Version: v, DSLJSON: "{}", PublishedAt: time.Now(), DeletedAt: at}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := chains.Delete(ctx, project, "R_NONE"); !errors.Is(err, workflow.ErrRootChainNotFound) {
		t.Fatalf("删除不存在的根链 err = %v", err)
	}
	if err := chains.Delete(ctx, project, "R_DEL"); err != nil {
		t.Fatal(err)
	}
	for chainID, want := range map[string][]string{"R_DEL": {"3"}, "R_KEEP": {"1", "2", "3"}} {
		got, err := releases.UsedVersions(ctx, project, chainID)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s 库里保留的版本 = %v, want %v", chainID, got, want)
		}
	}
}
