package repo

import (
	"context"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// 循环检查只查指定的根链、只取需要的字段，且由数据库过滤掉不引用根链的；没有要查的 ID 时不访问数据库。
func TestListCallCandidatesSQL(t *testing.T) {
	// 只生成 SQL、不连接数据库
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: "u:p@tcp(127.0.0.1:1)/x", SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	var sqls []string
	if err := db.Callback().Query().After("gorm:query").Register("test:record", func(tx *gorm.DB) {
		sqls = append(sqls, tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...))
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	roots, releases := NewRootChainRepo(db), NewRootChainReleaseRepo(db)

	_, _ = roots.ListCallCandidates(ctx, "p", nil)
	_, _ = releases.ListCurrentCallCandidates(ctx, "p", nil)
	if len(sqls) != 0 {
		t.Fatalf("empty ids should not query, got %v", sqls)
	}

	if _, err := roots.ListCallCandidates(ctx, "p", []string{"R2", "R3"}); err != nil {
		t.Fatal(err)
	}
	if _, err := releases.ListCurrentCallCandidates(ctx, "p", []string{"R2", "R3"}); err != nil {
		t.Fatal(err)
	}
	if len(sqls) != 2 {
		t.Fatalf("got %d queries, want 2: %v", len(sqls), sqls)
	}
	for _, q := range sqls {
		for _, part := range []string{"SELECT `chain_id`,`name`,`dsl_json` FROM", "'R2','R3'", "custom/RootChainCall", "`deleted_at` IS NULL"} {
			if !strings.Contains(q, part) {
				t.Errorf("sql missing %q: %s", part, q)
			}
		}
		if strings.Contains(q, "ORDER BY") {
			t.Errorf("sql should not sort rows with dsl_json: %s", q)
		}
	}
}
