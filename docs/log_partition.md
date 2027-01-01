# 日志表转换为「项目 + 周」分区

适用 `wf_node_logs`、`wf_activity_logs`。服务不会自动转换老表，需要手工执行一次；没转换的表照常使用，过期日志按小批量删除。

转换后由服务的每日清理任务（启动 1 分钟后执行一次，之后每 24 小时一次）维护分区：给新项目建分区、提前建好后 4 周的分区、按各项目的保留天数删除整周过期的分区。

每日清理任务还会把这两张表（不管有没有分区）改成压缩表，约省一半空间，只改一次。重建期间可以正常读写，但要临时占用额外磁盘，等锁超过 10 秒或失败则次日再试。
不想压缩的，手工执行 `ALTER TABLE wf_node_logs ROW_FORMAT=DYNAMIC KEY_BLOCK_SIZE=0`，程序不会再改回来。

下面以 `wf_node_logs` 为例，`wf_activity_logs` 把表名换掉即可，两张表分开做。先部署支持分区的版本，再转换。

## 1. 建分区表并交换

`AUTO_INCREMENT` 填 `SELECT MAX(id) + 10000000 FROM wf_node_logs` 的结果，保证新日志的 id 不会和回填的旧日志冲突。

```sql
CREATE TABLE wf_node_logs_new LIKE wf_node_logs;
ALTER TABLE wf_node_logs_new DROP PRIMARY KEY, ADD PRIMARY KEY (id, project, ts), AUTO_INCREMENT = 100000000;
ALTER TABLE wf_node_logs_new PARTITION BY RANGE COLUMNS (project, ts) (
  PARTITION p_rest VALUES LESS THAN (MAXVALUE, MAXVALUE)
);
RENAME TABLE wf_node_logs TO wf_node_logs_old, wf_node_logs_new TO wf_node_logs;
```

## 2. 重启服务，等分区建好

重启约 1 分钟后，应能看到每个项目每周一个分区：

```sql
SELECT PARTITION_NAME, PARTITION_DESCRIPTION, TABLE_ROWS FROM information_schema.PARTITIONS
WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'wf_node_logs' ORDER BY PARTITION_ORDINAL_POSITION;
```

**分区建好之前不要回填**：旧日志会全部落进 `p_rest`，之后拆分它要长时间锁表。

## 3. 分批回填旧日志

每批 2 万个 id，按 id 从新到旧。`ts = 0` 的空白记录不回填；早于保留天数的日志也不用回填，把 `100` 换成实际天数。回填期间旧日志会暂时查不全。

```sql
DELIMITER //
CREATE PROCEDURE wf_backfill_node_logs()
BEGIN
  DECLARE hi BIGINT UNSIGNED;
  SELECT MAX(id) INTO hi FROM wf_node_logs_old;
  WHILE hi > 0 DO
    INSERT IGNORE INTO wf_node_logs
      SELECT * FROM wf_node_logs_old
      WHERE id > IF(hi > 20000, hi - 20000, 0) AND id <= hi AND ts >= UNIX_TIMESTAMP() - 100 * 86400;
    SET hi = IF(hi > 20000, hi - 20000, 0);
    DO SLEEP(0.2);
  END WHILE;
END //
DELIMITER ;
CALL wf_backfill_node_logs();
DROP PROCEDURE wf_backfill_node_logs;
```

中断后可以直接重跑，已回填的会跳过。

## 4. 核对

两边行数应一致：

```sql
SELECT COUNT(*) FROM wf_node_logs_old WHERE ts >= UNIX_TIMESTAMP() - 90 * 86400;
SELECT COUNT(*) FROM wf_node_logs WHERE ts >= UNIX_TIMESTAMP() - 90 * 86400 AND id <= (SELECT MAX(id) FROM wf_node_logs_old);
```

确认无误后再由 DBA 删除 `wf_node_logs_old`，在此之前新旧两份数据都占磁盘。

## 回退

```sql
RENAME TABLE wf_node_logs TO wf_node_logs_part, wf_node_logs_old TO wf_node_logs;
```

交换后写入的新日志留在 `wf_node_logs_part`。
