package repo

import (
	"context"
	"errors"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

func TestLogWeekStart(t *testing.T) {
	// 2026-12-25 是周五，所在周从 12-21（周一）零点 UTC 开始
	want := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Unix()
	for _, ts := range []time.Time{
		time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 27, 23, 59, 59, 0, time.UTC),
	} {
		if got := logWeekStart(ts.Unix()); got != want {
			t.Errorf("logWeekStart(%s) = %d, want %d", ts, got, want)
		}
	}
}

func TestParseLogPartition(t *testing.T) {
	for desc, want := range map[string]logPartition{
		"MAXVALUE,MAXVALUE":    {Name: "p", Upper: math.MaxInt64},
		"'yangloan',0":         {Name: "p", Project: "yangloan"},
		"'yangloan',MAXVALUE":  {Name: "p", Project: "yangloan", Upper: math.MaxInt64},
		"'zam-loan_2',1766361": {Name: "p", Project: "zam-loan_2", Upper: 1766361},
	} {
		if got, err := parseLogPartition("p", desc); err != nil || got != want {
			t.Errorf("parse %s = %+v, %v; want %+v", desc, got, err, want)
		}
	}
	if _, err := parseLogPartition("p", "1766361"); err == nil {
		t.Error("按其它方式分区的表应报错，不能当成可删除的分区")
	}
}

func TestPlanLogPartitions(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	days := func(p string) int { return map[string]int{"b": 10}[p] + 20 } // b 30 天，其余 20 天
	rest := logPartition{Name: "p_rest", Upper: math.MaxInt64}

	alters, err := planLogPartitions([]logPartition{rest}, []string{"b", "a", "坏'名"}, days, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(alters) != 2 {
		t.Fatalf("只应为 a、b 建分区: %v", alters)
	}
	// b 从 11-25 所在周（11-23）到今天之后第 4 周（01-18 起）
	for _, s := range []string{"REORGANIZE PARTITION p_rest INTO (", "_gap VALUES LESS THAN ('b', 0)", "_20261123 ", "_20270118 ", "VALUES LESS THAN ('b', MAXVALUE)", "PARTITION p_rest VALUES LESS THAN (MAXVALUE, MAXVALUE)"} {
		if !strings.Contains(alters[0], s) {
			t.Errorf("缺少 %q: %s", s, alters[0])
		}
	}
	if strings.Contains(alters[0], "_20261116 ") || strings.Contains(alters[0], "_20270125 ") {
		t.Errorf("周分区范围超出预期: %s", alters[0])
	}
	// a 排在 b 前面，要从 b 的 gap 分区拆
	if !strings.HasPrefix(alters[1], "REORGANIZE PARTITION "+newLogPartition("b", 0).Name+" INTO (") {
		t.Errorf("a 应从 b 的 gap 拆出: %s", alters[1])
	}

	w := func(m time.Month, d int) int64 { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC).Unix() }
	parts := []logPartition{newLogPartition("b", 0), newLogPartition("b", w(11, 23)), newLogPartition("b", w(11, 30)),
		newLogPartition("b", w(12, 28)), newLogPartition("b", math.MaxInt64), rest}
	alters, err = planLogPartitions(parts, []string{"b"}, days, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(alters) != 2 || !strings.HasPrefix(alters[0], "REORGANIZE PARTITION "+parts[4].Name+" INTO (PARTITION "+newLogPartition("b", w(12, 28)+logWeekSeconds).Name+" ") {
		t.Fatalf("应从已有最后一周接着补: %v", alters)
	}
	// 保留 30 天的界限是 11-25：上界 11-23 的整周过期，上界 11-30 的那周还有未过期日志
	if alters[1] != "DROP PARTITION "+parts[1].Name {
		t.Errorf("只应删除整周过期的分区: %s", alters[1])
	}
}

// TestEnableBinlogCompressionMySQL 会改实例级参数，只在 WF_LOG_PARTITION_TEST_DSN 指向一次性实例的管理员账号时运行。
func TestEnableBinlogCompressionMySQL(t *testing.T) {
	dsn := os.Getenv("WF_LOG_PARTITION_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_LOG_PARTITION_TEST_DSN，跳过")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	expect := func(wantChanged, wantOn bool) {
		t.Helper()
		changed, err := EnableBinlogCompression(context.Background(), db)
		if err != nil || changed != wantChanged {
			t.Fatalf("changed = %v, %v; want %v", changed, err, wantChanged)
		}
		var on bool
		if err := db.Raw("SELECT @@GLOBAL.binlog_transaction_compression").Scan(&on).Error; err != nil || on != wantOn {
			t.Fatalf("on = %v, %v; want %v", on, err, wantOn)
		}
	}
	expect(true, true)
	expect(false, true)
	// DBA 手工关闭后不再打开
	if err := db.Exec("SET PERSIST binlog_transaction_compression = OFF").Error; err != nil {
		t.Fatal(err)
	}
	expect(false, false)
	if err := db.Exec("RESET PERSIST binlog_transaction_compression").Error; err != nil {
		t.Fatal(err)
	}
}

// TestCleanupExpiredLogsMySQL 在真实 MySQL 上验证清理：未分区的表、转换为分区后的表、AutoMigrate 不改动两种表结构。
// 会建表、删数据，只在 WF_LOG_PARTITION_TEST_DSN 指向一次性空库时运行。
func TestCleanupExpiredLogsMySQL(t *testing.T) {
	dsn := os.Getenv("WF_LOG_PARTITION_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_LOG_PARTITION_TEST_DSN，跳过")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	all := []any{&models.NodeLogModel{}, &models.ActivityLogModel{}}
	for _, m := range all {
		if db.Migrator().HasTable(m) {
			t.Fatal("库里已有日志表，只能指向一次性空库")
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := db.AutoMigrate(all...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Migrator().DropTable(all...) })
	// migrateKeeps 再跑一次 AutoMigrate，表结构不能变
	migrateKeeps := func(table string) {
		t.Helper()
		ddl := func() string {
			var name, s string
			if err := db.Raw("SHOW CREATE TABLE "+table).Row().Scan(&name, &s); err != nil {
				t.Fatal(err)
			}
			return s
		}
		before := ddl()
		if err := db.AutoMigrate(all...); err != nil {
			t.Fatalf("AutoMigrate: %v", err)
		}
		if after := ddl(); after != before {
			t.Fatalf("AutoMigrate 改动了 %s:\n%s\n-->\n%s", table, before, after)
		}
	}

	ctx, now := context.Background(), time.Now()
	for _, table := range []string{"wf_node_logs", "wf_activity_logs"} {
		t.Run(table, func(t *testing.T) {
			retention := map[string]int{"a": 30}
			days := func(p string) int {
				if d := retention[p]; d > 0 {
					return d
				}
				return 100
			}
			add := func(project string, age int) {
				t.Helper()
				at := now.AddDate(0, 0, -age)
				var err error
				if table == "wf_node_logs" {
					err = db.Create(&models.NodeLogModel{Project: project, Timestamp: at.Unix(), CreatedAt: at, Payload: "{}", Arguments: "{}"}).Error
				} else {
					err = db.Create(&models.ActivityLogModel{Project: project, Timestamp: at.Unix(), CreatedAt: at, Payload: "{}"}).Error
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			ages := func(project string) (out []int) {
				t.Helper()
				var ts []int64
				if err := db.Table(table).Where("project = ?", project).Order("ts").Pluck("ts", &ts).Error; err != nil {
					t.Fatal(err)
				}
				for _, v := range ts {
					out = append(out, int(math.Round(float64(now.Unix()-v)/86400)))
				}
				return out
			}
			expect := func(project string, want ...int) {
				t.Helper()
				if got := ages(project); !slices.Equal(got, want) {
					t.Errorf("%s 剩余日志（天前）= %v, want %v", project, got, want)
				}
			}
			clean := func(projects ...string) int64 {
				t.Helper()
				n, err := CleanupExpiredLogs(ctx, db, table, projects, days)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}

			rowFormat := func() string {
				t.Helper()
				var opts string
				if err := db.Raw("SELECT LOWER(CREATE_OPTIONS) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?", table).Scan(&opts).Error; err != nil {
					t.Fatal(err)
				}
				return opts
			}
			const compressed = "row_format=compressed key_block_size=8"

			// 老表：主键只有 id，未分区
			exec("ALTER TABLE " + table + " DROP PRIMARY KEY, ADD PRIMARY KEY (id)")
			migrateKeeps(table)
			for _, age := range []int{200, 50, 20, 1} {
				add("a", age)
				add("b", age)
			}
			if n := clean("a", "b"); n != 3 {
				t.Errorf("deleted = %d, want 3", n)
			}
			expect("a", 20, 1)
			expect("b", 50, 20, 1)
			if got := rowFormat(); !strings.Contains(got, compressed) {
				t.Errorf("清理后应为压缩表: %s", got)
			}
			// 手工改回不压缩的，不再自动改成压缩
			exec("ALTER TABLE " + table + " ROW_FORMAT=DYNAMIC KEY_BLOCK_SIZE=0")
			clean("a", "b")
			if got := rowFormat(); strings.Contains(got, "compressed") {
				t.Errorf("手工指定的行格式被改动: %s", got)
			}
			exec("ALTER TABLE " + table + " ROW_FORMAT=DEFAULT")

			// 转换为分区表
			exec("ALTER TABLE " + table + " DROP PRIMARY KEY, ADD PRIMARY KEY (id, project, ts)")
			exec("ALTER TABLE " + table + " PARTITION BY RANGE COLUMNS (project, ts) (PARTITION p_rest VALUES LESS THAN (MAXVALUE, MAXVALUE))")
			add("a0", 200) // 没有登记的项目，留在 gap 分区按行清理
			add("a0", 5)
			if n := clean("a", "b"); n != 1 {
				t.Errorf("deleted = %d, want 1", n)
			}
			migrateKeeps(table)
			if got := rowFormat(); !strings.Contains(got, compressed) {
				t.Errorf("分区表清理后应为压缩表: %s", got)
			}
			expect("a", 20, 1)
			expect("a0", 5)
			expect("b", 50, 20, 1)
			parts, err := listLogPartitions(db, table)
			if err != nil {
				t.Fatal(err)
			}
			if alters, err := planLogPartitions(parts, []string{"a", "b"}, days, time.Now()); err != nil || len(alters) != 0 {
				t.Errorf("重复执行不应再改分区: %v, %v", alters, err)
			}

			// 改短 a 的保留天数只删 a 的分区；新登记的 a0 从 gap 拆出，数据不丢
			retention["a"] = 10
			if n := clean("a", "a0", "b"); n != 0 {
				t.Errorf("过期数据应随分区删除，逐行删除了 %d 条", n)
			}
			expect("a", 1)
			expect("a0", 5)
			expect("b", 50, 20, 1)
			add("b", 1)
			expect("b", 50, 20, 1, 1)

			// 其它实例持有锁时跳过
			if err := db.Connection(func(tx *gorm.DB) error {
				if err := tx.Exec("DO GET_LOCK(?, 0)", logCleanupLock).Error; err != nil {
					return err
				}
				if _, err := CleanupExpiredLogs(ctx, db, table, nil, days); !errors.Is(err, ErrLogCleanupRunning) {
					t.Errorf("err = %v, want ErrLogCleanupRunning", err)
				}
				return tx.Exec("DO RELEASE_LOCK(?)", logCleanupLock).Error
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	// 列表按时间范围过滤（分区表），日志按时间顺序写入
	exec("TRUNCATE TABLE wf_node_logs")
	exec("TRUNCATE TABLE wf_activity_logs")
	for _, age := range []int{50, 20, 1, 1} {
		at := now.AddDate(0, 0, -age)
		if err := errors.Join(
			db.Create(&models.NodeLogModel{Project: "b", Timestamp: at.Unix(), CreatedAt: at, Payload: "{}", Arguments: "{}"}).Error,
			db.Create(&models.ActivityLogModel{Project: "b", Timestamp: at.Unix(), CreatedAt: at, Payload: "{}"}).Error,
		); err != nil {
			t.Fatal(err)
		}
	}
	for days, want := range map[int]int64{30: 3, 7: 2, 0: 0} {
		start := now.AddDate(0, 0, -days).Unix() + 1
		if _, total, err := NewNodeLogRepo(db).ListByFilter(ctx, "b", &workflow.NodeLogFilter{Start: start}); err != nil || total != want {
			t.Errorf("node 最近 %d 天 total = %d, %v; want %d", days, total, err, want)
		}
		if _, total, err := NewActivityLogRepo(db).ListByActivity(ctx, "b", "", &workflow.ActivityLogFilter{Start: start}); err != nil || total != want {
			t.Errorf("activity 最近 %d 天 total = %d, %v; want %d", days, total, err, want)
		}
	}
}
