package repo

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 运行日志（wf_node_logs / wf_activity_logs）的过期清理与分区维护。
//
// 两张表可以手工转换为按「项目 + 周」分区（SQL 见 docs/log_partition.md），即 RANGE COLUMNS(project, ts)，
// 每个项目按 project 字节序依次占一段：
//
//	(P, 0)         gap 分区：排在 P 之前、还没有自己分区的项目
//	(P, 周界)...    每周一个分区
//	(P, MAXVALUE)  max 分区：超出已建周分区的日志，正常为空
//
// 最后是全表兜底分区 (MAXVALUE, MAXVALUE)。分区化的表过期时直接删整周分区；
// 没有分区的表、以及 gap / 兜底分区里的零散日志，按项目小批量 DELETE。

const (
	logWeekSeconds = 7 * 24 * 3600
	// logWeekOffset 1970-01-05（周一）零点，周分区统一按 UTC 周一零点对齐
	logWeekOffset = 4 * 24 * 3600
	// logPartitionAheadWeeks 提前建好的未来周分区数
	logPartitionAheadWeeks = 4
	logDeleteBatch         = 500
	// logDDLLockWait 分区 DDL 等元数据锁的秒数：等锁期间会挡住该表的所有读写，拿不到就放弃，次日再试
	logDDLLockWait = 10
	logCleanupLock = "wf_log_cleanup"
)

// logProjectIndex 各日志表 (project, id) 索引名，由 model 标签维护。
var logProjectIndex = map[string]string{
	"wf_node_logs":     "idx_nl_proj_id",
	"wf_activity_logs": "idx_al_proj_id",
}

// ErrLogCleanupRunning 其它实例正在清理。
var ErrLogCleanupRunning = errors.New("log cleanup is running on another instance")

// logPartition 一个分区。Upper 为 ts 上界（不含），math.MaxInt64 表示 MAXVALUE；Project 为空表示全表兜底分区。
type logPartition struct {
	Name    string
	Project string
	Upper   int64
}

// logPartitionProject 能建分区的项目 ID：DDL 不支持占位符，只接受这些字符；其它项目的日志留在 gap / 兜底分区按行清理。
var (
	logPartitionProject = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)
	logPartitionDesc    = regexp.MustCompile(`^'([A-Za-z0-9_.\-]+)',(\d+|MAXVALUE)$`)
)

func parseLogPartition(name, desc string) (logPartition, error) {
	if desc == "MAXVALUE,MAXVALUE" {
		return logPartition{Name: name, Upper: math.MaxInt64}, nil
	}
	m := logPartitionDesc.FindStringSubmatch(desc)
	if m == nil {
		return logPartition{}, fmt.Errorf("unexpected log partition %s: %s", name, desc)
	}
	p := logPartition{Name: name, Project: m[1], Upper: math.MaxInt64}
	if m[2] != "MAXVALUE" {
		upper, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return logPartition{}, fmt.Errorf("log partition %s: %w", name, err)
		}
		p.Upper = upper
	}
	return p, nil
}

// isWeek 是否周分区（可以整个删除）。
func (p logPartition) isWeek() bool {
	return p.Project != "" && p.Upper > 0 && p.Upper < math.MaxInt64
}

func (p logPartition) ddl() string {
	project, upper := "MAXVALUE", "MAXVALUE"
	if p.Project != "" {
		project = "'" + p.Project + "'"
	}
	if p.Upper < math.MaxInt64 {
		upper = strconv.FormatInt(p.Upper, 10)
	}
	return fmt.Sprintf("PARTITION %s VALUES LESS THAN (%s, %s)", p.Name, project, upper)
}

func newLogPartition(project string, upper int64) logPartition {
	suffix := "max"
	switch {
	case upper == 0:
		suffix = "gap"
	case upper < math.MaxInt64:
		suffix = time.Unix(upper-logWeekSeconds, 0).UTC().Format("20060102")
	}
	return logPartition{
		Name:    fmt.Sprintf("p_%08x_%s", crc32.ChecksumIEEE([]byte(project)), suffix),
		Project: project,
		Upper:   upper,
	}
}

func logWeekStart(ts int64) int64 {
	return ts - (ts-logWeekOffset)%logWeekSeconds
}

// planLogPartitions 对照现有分区算出要执行的 ALTER（不含表名）：给新项目建分区、补未来的周分区、删除整周过期的分区。
func planLogPartitions(parts []logPartition, projects []string, days func(string) int, now time.Time) ([]string, error) {
	parts = append([]logPartition(nil), parts...)
	var alters []string
	// split 把第 i 个分区拆成 add + 它自己
	split := func(i int, add []logPartition) {
		add = append(add, parts[i])
		defs := make([]string, 0, len(add))
		for _, p := range add {
			defs = append(defs, p.ddl())
		}
		alters = append(alters, fmt.Sprintf("REORGANIZE PARTITION %s INTO (%s)", parts[i].Name, strings.Join(defs, ", ")))
		parts = append(parts[:i:i], append(add, parts[i+1:]...)...)
	}
	cutoff := func(project string) int64 { return now.AddDate(0, 0, -days(project)).Unix() }
	weeks := func(project string, from int64) (out []logPartition) {
		for upper := from + logWeekSeconds; upper <= logWeekStart(now.Unix())+(logPartitionAheadWeeks+1)*logWeekSeconds; upper += logWeekSeconds {
			out = append(out, newLogPartition(project, upper))
		}
		return out
	}

	managed := map[string]bool{}
	for _, p := range parts {
		managed[p.Project] = true
	}
	for _, project := range projects {
		if managed[project] || !logPartitionProject.MatchString(project) {
			continue
		}
		managed[project] = true
		i := 0
		for i < len(parts) && parts[i].Project != "" && parts[i].Project < project {
			i++
		}
		if i == len(parts) || (parts[i].Project != "" && parts[i].Upper != 0) {
			return nil, fmt.Errorf("no gap partition for project %s", project)
		}
		add := append([]logPartition{newLogPartition(project, 0)}, weeks(project, logWeekStart(cutoff(project)))...)
		split(i, append(add, newLogPartition(project, math.MaxInt64)))
	}

	var expired []string
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		if p.isWeek() && p.Upper <= cutoff(p.Project) {
			expired = append(expired, p.Name)
		}
		if p.Project == "" || p.Upper != math.MaxInt64 {
			continue
		}
		from := logWeekStart(cutoff(p.Project))
		if i > 0 && parts[i-1].Project == p.Project && parts[i-1].isWeek() {
			from = parts[i-1].Upper
		}
		if add := weeks(p.Project, from); len(add) > 0 {
			split(i, add)
			i += len(add)
		}
	}
	if len(expired) > 0 {
		alters = append(alters, "DROP PARTITION "+strings.Join(expired, ", "))
	}
	return alters, nil
}

// CleanupExpiredLogs 清理一张日志表，并保证它是压缩表：days 返回项目的保留天数，projects 为需要有自己分区的项目。返回逐行删除的条数。
// 多实例同时执行时只有一个拿到锁，其余返回 ErrLogCleanupRunning。
func CleanupExpiredLogs(ctx context.Context, db *gorm.DB, table string, projects []string, days func(string) int) (int64, error) {
	var deleted int64
	// GET_LOCK 和 lock_wait_timeout 都是会话级的，必须固定在同一个连接上
	err := db.WithContext(ctx).Connection(func(tx *gorm.DB) (err error) {
		var locked int
		if err := tx.Raw("SELECT COALESCE(GET_LOCK(?, 0), 0)", logCleanupLock).Scan(&locked).Error; err != nil {
			return fmt.Errorf("get log cleanup lock: %w", err)
		}
		if locked != 1 {
			return ErrLogCleanupRunning
		}
		// 连接会还回连接池；用不随 ctx 取消的会话还原，避免锁一直占着
		restore := tx.WithContext(context.WithoutCancel(ctx))
		defer func() {
			err = errors.Join(err, restore.Exec("DO RELEASE_LOCK(?)", logCleanupLock).Error)
		}()

		now := time.Now()
		loose, err := maintainLogPartitions(tx, restore, table, projects, days, now)
		if err != nil {
			return err
		}
		if deleted, err = deleteExpiredLogRows(tx, table, loose, days, now); err != nil {
			return err
		}
		return compressLogTable(tx, restore, table)
	})
	return deleted, err
}

// compressLogTable 把日志表改成压缩表，约省一半空间；之后新建的分区自动沿用。
// 只处理没有指定过行格式的表：改过的不重复改，DBA 手工指定 ROW_FORMAT=DYNAMIC 的也不会再改回压缩。
func compressLogTable(tx, restore *gorm.DB, table string) (err error) {
	var pending int64
	if err := tx.Raw("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? "+
		"AND CREATE_OPTIONS NOT LIKE '%row_format=%'", table).Scan(&pending).Error; err != nil {
		return fmt.Errorf("check row format of %s: %w", table, err)
	}
	if pending == 0 {
		return nil
	}
	if err := tx.Exec("SET SESSION lock_wait_timeout = ?", logDDLLockWait).Error; err != nil {
		return fmt.Errorf("set lock_wait_timeout: %w", err)
	}
	defer func() {
		err = errors.Join(err, restore.Exec("SET SESSION lock_wait_timeout = DEFAULT").Error)
	}()
	// LOCK=NONE：重建期间照常读写，做不到时直接报错而不是锁表
	if err := tx.Exec("ALTER TABLE " + table + " ROW_FORMAT=COMPRESSED KEY_BLOCK_SIZE=8, ALGORITHM=INPLACE, LOCK=NONE").Error; err != nil {
		return fmt.Errorf("compress %s: %w", table, err)
	}
	return nil
}

// EnableBinlogCompression 开启 MySQL 实例的 binlog 压缩（对整个实例的新连接生效），返回这次是否做了修改。
// 已开启、不支持（8.0.20 以下）时不处理；用 SET PERSIST 设过的以已有设置为准，DBA 手工关闭后不会再打开。
func EnableBinlogCompression(ctx context.Context, db *gorm.DB) (bool, error) {
	var pending int64
	if err := db.WithContext(ctx).Raw("SELECT COUNT(*) FROM performance_schema.global_variables " +
		"WHERE VARIABLE_NAME = 'binlog_transaction_compression' AND VARIABLE_VALUE = 'OFF' AND NOT EXISTS " +
		"(SELECT 1 FROM performance_schema.persisted_variables WHERE VARIABLE_NAME = 'binlog_transaction_compression')").Scan(&pending).Error; err != nil {
		return false, fmt.Errorf("check binlog compression: %w", err)
	}
	if pending == 0 {
		return false, nil
	}
	if err := db.WithContext(ctx).Exec("SET PERSIST binlog_transaction_compression = ON").Error; err != nil {
		return false, fmt.Errorf("enable binlog compression: %w", err)
	}
	return true, nil
}

// maintainLogPartitions 维护分区，返回需要按行清理的分区名；表未分区时返回空。
func maintainLogPartitions(tx, restore *gorm.DB, table string, projects []string, days func(string) int, now time.Time) (loose []string, err error) {
	parts, err := listLogPartitions(tx, table)
	if err != nil || len(parts) == 0 {
		return nil, err
	}
	alters, err := planLogPartitions(parts, projects, days, now)
	if err != nil {
		return nil, err
	}
	if len(alters) > 0 {
		if err := tx.Exec("SET SESSION lock_wait_timeout = ?", logDDLLockWait).Error; err != nil {
			return nil, fmt.Errorf("set lock_wait_timeout: %w", err)
		}
		defer func() {
			err = errors.Join(err, restore.Exec("SET SESSION lock_wait_timeout = DEFAULT").Error)
		}()
		for _, alter := range alters {
			if err := tx.Exec("ALTER TABLE " + table + " " + alter).Error; err != nil {
				return nil, fmt.Errorf("maintain partitions of %s: %w", table, err)
			}
		}
		if parts, err = listLogPartitions(tx, table); err != nil {
			return nil, err
		}
	}
	for _, p := range parts {
		if p.Project == "" || p.Upper == 0 {
			loose = append(loose, p.Name)
		}
	}
	return loose, nil
}

func listLogPartitions(tx *gorm.DB, table string) ([]logPartition, error) {
	var rows []struct {
		Name string
		Expr string
		Desc string
	}
	if err := tx.Raw("SELECT PARTITION_NAME AS name, PARTITION_EXPRESSION AS expr, PARTITION_DESCRIPTION AS `desc` "+
		"FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND PARTITION_NAME IS NOT NULL "+
		"ORDER BY PARTITION_ORDINAL_POSITION", table).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("list partitions of %s: %w", table, err)
	}
	parts := make([]logPartition, 0, len(rows))
	for _, r := range rows {
		if strings.ReplaceAll(r.Expr, " ", "") != "`project`,`ts`" {
			return nil, fmt.Errorf("%s is not partitioned by (project, ts): %s", table, r.Expr)
		}
		p, err := parseLogPartition(r.Name, r.Desc)
		if err != nil {
			return nil, err
		}
		parts = append(parts, p)
	}
	return parts, nil
}

// firstLogIDSince 返回 since 起写入的第一条日志 id（没有则返回最大值）；id 随写入时间递增，可用 id 代替时间过滤。
// 二级索引都自带 id，按 id 过滤不用回表；老表的索引不含 ts，按 ts 过滤几百万行要回表 20 秒以上。
func firstLogIDSince(db *gorm.DB, from string, since time.Time) (uint64, error) {
	var ids []uint64
	if err := db.Raw("SELECT id FROM "+from+" WHERE created_at >= ? ORDER BY created_at, id LIMIT 1", since).Scan(&ids).Error; err != nil {
		return 0, fmt.Errorf("locate first log id of %s: %w", from, err)
	}
	if len(ids) == 0 {
		return math.MaxInt64, nil
	}
	return ids[0], nil
}

// deleteExpiredLogRows 按项目小批量删除过期日志；partitions 非空时只处理这些分区。
func deleteExpiredLogRows(tx *gorm.DB, table string, partitions []string, days func(string) int, now time.Time) (int64, error) {
	from := table
	if len(partitions) > 0 {
		from += " PARTITION (" + strings.Join(partitions, ", ") + ")"
	}
	var projects []string
	if err := tx.Raw("SELECT DISTINCT project FROM " + from).Scan(&projects).Error; err != nil {
		return 0, fmt.Errorf("list projects of %s: %w", table, err)
	}
	var deleted int64
	for _, project := range projects {
		before := now.AddDate(0, 0, -days(project))
		// 只扫保留期之前的 id，避免每次扫完该项目全部日志
		bound, err := firstLogIDSince(tx, from, before)
		if err != nil {
			return deleted, err
		}
		var last uint64
		for {
			var ids []uint64
			if err := tx.Raw("SELECT id FROM "+from+" FORCE INDEX ("+logProjectIndex[table]+") "+
				"WHERE project = ? AND id > ? AND id < ? AND created_at < ? ORDER BY id LIMIT ?",
				project, last, bound, before, logDeleteBatch).Scan(&ids).Error; err != nil {
				return deleted, fmt.Errorf("list expired rows of %s: %w", table, err)
			}
			if len(ids) == 0 {
				break
			}
			result := tx.Exec("DELETE FROM "+from+" WHERE project = ? AND id IN ?", project, ids)
			if result.Error != nil {
				return deleted, fmt.Errorf("delete expired rows of %s: %w", table, result.Error)
			}
			deleted += result.RowsAffected
			last = ids[len(ids)-1]
		}
	}
	return deleted, nil
}
