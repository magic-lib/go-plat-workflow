package repo

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// 日志和统计的每条查询都要带数据库侧时限（COUNT 和取列表两条都要），没有截止时间时不带。
func TestLogQueriesCarryReadLimit(t *testing.T) {
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: "u:p@tcp(127.0.0.1:1)/x", SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	var sqls []string
	record := func(tx *gorm.DB) { sqls = append(sqls, tx.Statement.SQL.String()) }
	if err := db.Callback().Query().After("gorm:query").Register("test:record", record); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Row().After("gorm:row").Register("test:record_row", record); err != nil {
		t.Fatal(err)
	}
	nodes, acts := NewNodeLogRepo(db), NewActivityLogRepo(db)
	since := time.Now().AddDate(0, 0, -7)
	queries := map[string]struct {
		run  func(ctx context.Context)
		want int
	}{
		"node 列表": {func(ctx context.Context) {
			_, _, _ = nodes.ListByFilter(ctx, "p", &workflow.NodeLogFilter{Keyword: "k"})
		}, 2},
		"activity 列表": {func(ctx context.Context) { _, _, _ = acts.ListByActivity(ctx, "p", "", nil) }, 2},
		"按天统计":        {func(ctx context.Context) { _, _ = nodes.StatsByDay(ctx, "p", "", "", 7) }, 1},
		"执行统计":        {func(ctx context.Context) { _, _ = nodes.ExecBuckets(ctx, "p", "", since) }, 1},
		"总数":          {func(ctx context.Context) { _, _, _ = nodes.NodeTotals(ctx, "p", "", since) }, 1},
		"报错排行":        {func(ctx context.Context) { _, _ = nodes.ErrorGroups(ctx, "p", "", since, 10) }, 1},
	}
	// ctx 剩 30 秒，数据库侧晚 1 秒，约 31000 毫秒
	hinted := regexp.MustCompile(`^SELECT /\*\+ MAX_EXECUTION_TIME\((30[5-9]\d\d|31000)\) \*/ `)
	for name, q := range queries {
		sqls = nil
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		q.run(ctx)
		cancel()
		if len(sqls) < q.want {
			t.Fatalf("%s: 记录到 %d 条 SQL，期望 %d: %v", name, len(sqls), q.want, sqls)
		}
		// 子查询也会先记录一条，时限只在最外层有效，只看最后 want 条
		for _, s := range sqls[len(sqls)-q.want:] {
			if !hinted.MatchString(s) {
				t.Errorf("%s: 没有带时限: %s", name, s)
			}
		}
		sqls = nil
		q.run(context.Background())
		for _, s := range sqls {
			if strings.Contains(s, "MAX_EXECUTION_TIME") {
				t.Errorf("%s: 没有截止时间却带了时限: %s", name, s)
			}
		}
	}
}
