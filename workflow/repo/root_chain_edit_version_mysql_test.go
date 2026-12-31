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

// TestRootChainUpdateEditVersionMySQL 在真实 MySQL 上验证根链草稿的乐观锁：
// 带正确版本号保存成功并加 1，带旧版本号保存返回 ErrRootChainEditConflict，不带版本号照常保存。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN（只能指向 test 库）后运行，测试数据用独立项目名，结束后按项目物理删除。
func TestRootChainUpdateEditVersionMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 根链乐观锁测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	const project = "__edit_version_test__"
	cleanup := func() {
		if err := db.Unscoped().Where("project = ?", project).Delete(&models.RootChainModel{}).Error; err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}
	cleanup()
	defer cleanup()

	ctx := context.Background()
	r := NewRootChainRepo(db)
	def := &workflow.RootChainDef{Project: project, Name: "t", DSLJSON: "{}", Status: 1}
	if err := r.Create(ctx, def); err != nil {
		t.Fatal(err)
	}
	save := func(base *int) (*workflow.RootChainDef, error) {
		d := *def
		d.BaseEditVersion = base
		return &d, r.Update(ctx, &d)
	}
	v0 := 0
	d1, err := save(&v0)
	if err != nil || d1.EditVersion != 1 {
		t.Fatalf("base=0 保存应成功且版本为 1: version=%d err=%v", d1.EditVersion, err)
	}
	// 另一个页面仍拿着版本 0 保存：冲突
	if _, err := save(&v0); !errors.Is(err, workflow.ErrRootChainEditConflict) {
		t.Fatalf("旧版本号保存应返回冲突，got %v", err)
	}
	// 用户确认强制覆盖（不带版本号）：照常保存并加 1
	d2, err := save(nil)
	if err != nil || d2.EditVersion != 2 {
		t.Fatalf("不带版本号保存应成功且版本为 2: version=%d err=%v", d2.EditVersion, err)
	}
	v2 := 2
	if d3, err := save(&v2); err != nil || d3.EditVersion != 3 {
		t.Fatalf("base=2 保存应成功且版本为 3: version=%d err=%v", d3.EditVersion, err)
	}
	// 不存在的根链：仍按未找到处理，Build 据此走新建
	missing := *def
	missing.ChainID = "R_NOT_EXIST"
	missing.BaseEditVersion = &v0
	if err := r.Update(ctx, &missing); !errors.Is(err, workflow.ErrRootChainNotFound) {
		t.Fatalf("不存在的根链应返回 ErrRootChainNotFound，got %v", err)
	}
}
