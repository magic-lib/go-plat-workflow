package web

import (
	"fmt"
	"os"
	"strings"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// collectorOwnerID 日志收集器的归属方 ID：同一个数据库的服务（含多副本）相同，不同数据库的服务不同。
// 优先取环境变量 WF_COLLECTOR_OWNER；否则按当前 MySQL 实例（hostname:port/库名 + server_uuid）生成。
// 取不到时返回空串，收集器不做收集权控制（与旧版本行为一致）。
func collectorOwnerID(db *gorm.DB) string {
	if v := strings.TrimSpace(os.Getenv("WF_COLLECTOR_OWNER")); v != "" {
		return v
	}
	var row struct {
		ServerUUID string `gorm:"column:server_uuid"`
		Hostname   string `gorm:"column:hostname"`
		Port       int    `gorm:"column:port"`
		DBName     string `gorm:"column:db_name"`
	}
	err := db.Raw("SELECT @@server_uuid AS server_uuid, @@hostname AS hostname, @@port AS port, DATABASE() AS db_name").
		Scan(&row).Error
	if err != nil || row.ServerUUID == "" {
		log.Warn().Err(err).Msg("collector owner: query mysql identity failed, collect owner check disabled; set WF_COLLECTOR_OWNER to enable")
		return ""
	}
	return formatCollectorOwnerID(row.Hostname, row.Port, row.DBName, row.ServerUUID)
}

// formatCollectorOwnerID 拼接归属方 ID，如 mysql-01:3306/workflow#3f2a9c1e。
func formatCollectorOwnerID(hostname string, port int, dbName, serverUUID string) string {
	short := serverUUID
	if len(short) > 8 {
		short = short[:8]
	}
	return fmt.Sprintf("%s:%d/%s#%s", hostname, port, dbName, short)
}

// reconcileCollector 环境配置变更后异步触发收集器立即同步监听任务（连 Redis 可能较慢，不阻塞接口返回）。
func (ws *WebServer) reconcileCollector() {
	if ws.collector != nil {
		go ws.collector.Reconcile()
	}
}
