package repo

import (
	"context"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// newDryRunDB 只生成 SQL、不连接数据库；执行过的 SQL 依次追加到返回的切片。
func newDryRunDB(t *testing.T) (*gorm.DB, *[]string) {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: "u:p@tcp(127.0.0.1:1)/x", SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, SkipDefaultTransaction: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	sqls := &[]string{}
	record := func(tx *gorm.DB) {
		*sqls = append(*sqls, tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...))
	}
	if err := db.Callback().Create().After("gorm:create").Register("test:record", record); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Update().After("gorm:update").Register("test:record", record); err != nil {
		t.Fatal(err)
	}
	return db, sqls
}

// 更新子链：带大类才写 kind 列，留空沿用库里原值
func TestSubChainUpdateKind(t *testing.T) {
	db, sqls := newDryRunDB(t)
	r := &SubChainRepo{db: db}
	for _, kind := range []string{"", models.NodeKindAction} {
		_ = r.Update(context.Background(), &workflow.SubChainDef{Project: "p", ChainID: "F1", Kind: kind})
	}
	if len(*sqls) != 2 {
		t.Fatalf("sqls=%v", *sqls)
	}
	if strings.Contains((*sqls)[0], "`kind`") {
		t.Errorf("大类留空不应更新 kind: %s", (*sqls)[0])
	}
	if !strings.Contains((*sqls)[1], "`kind`='action'") {
		t.Errorf("应更新 kind: %s", (*sqls)[1])
	}
}

// 批量写入：新增时大类留空取默认值；冲突更新时只有带大类的那批才更新 kind 列
func TestUpsertSubChainsKind(t *testing.T) {
	db, sqls := newDryRunDB(t)
	var m models.SubChainModel
	m.FromDef(&workflow.SubChainDef{Project: "p", ChainID: "F1"})
	if m.Kind != models.NodeKindCondition {
		t.Fatalf("默认大类=%q", m.Kind)
	}
	for _, columns := range [][]string{{"name"}, {"name", "kind"}} {
		if err := upsertSubChains(db, []models.SubChainModel{m}, columns); err != nil {
			t.Fatal(err)
		}
	}
	if s := (*sqls)[0]; !strings.Contains(s, "'condition'") || strings.Contains(s, "`kind`=VALUES(`kind`)") {
		t.Errorf("大类留空：新增写默认值、冲突不更新 kind: %s", s)
	}
	if s := (*sqls)[1]; !strings.Contains(s, "`kind`=VALUES(`kind`)") {
		t.Errorf("带大类：冲突时应更新 kind: %s", s)
	}
}
