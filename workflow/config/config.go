// Package config 提供程序启动配置的加载能力。
//
// 基于 github.com/magic-lib/go-plat-startupcfg/startupcfg 读取配置文件。
// 启动时若未通过命令行 flag 或环境变量（DB_DSN / LISTEN_ADDR）提供配置，
// 则从本目录下的 app.yaml 配置文件中读取，作为兜底配置。
package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/magic-lib/go-plat-startupcfg/startupcfg"
	"github.com/magic-lib/go-plat-utils/conv"
)

// 配置文件中各配置项的 key 名（与 app.yaml 保持一致）。
const (
	// mysqlConnectName 配置文件中 mysql 连接项的 key 名。
	mysqlConnectName = "mysql_connect"
	// hostPortKey 配置文件中 custom.normal 下监听地址的 key 名。
	hostPortKey = "host_port"
	// feishuAlertWebhookKey 配置文件中 custom.normal 下飞书告警机器人地址的 key 名。
	feishuAlertWebhookKey = "feishu_alert_webhook"
	// mysqlLogRetentionDaysKey 配置文件中 custom.normal 下数据保留天数的 key 名。
	mysqlLogRetentionDaysKey = "mysql_log_retention_days"
	// normalKey 配置文件中 custom.normal 段的 key 名。
	normalKey = "normal"
	// rootChainPoolMaxVersionsKey 配置文件中 custom.normal 下
	// 「每条根链在 rulego 引擎池中最多保留的版本实例数量」的 key 名。
	rootChainPoolMaxVersionsKey = "root_chain_pool_max_versions"
	// rootChainPoolTTLMinutesKey 配置文件中 custom.normal 下
	// 「非在线版本在引擎池中的最长存活时间（分钟）」的 key 名。
	rootChainPoolTTLMinutesKey = "root_chain_pool_ttl_minutes"
	// rootChainBroadcastEnabledKey 配置文件中 custom.normal 下
	// 「是否启用跨副本根链失效广播（Redis pub/sub）」的 key 名。
	rootChainBroadcastEnabledKey = "root_chain_broadcast_enabled"
	// activityOfflineAlertEnabledKey 配置文件中 custom.normal 下
	// 「是否启用 Activity 离线告警」的 key 名（总开关）。
	activityOfflineAlertEnabledKey = "activity_offline_alert_enabled"
	// activityOfflineAlertThresholdSecKey 配置文件中 custom.normal 下
	// 「判定 Activity 离线所需的心跳中断时长（秒）」的 key 名。
	activityOfflineAlertThresholdSecKey = "activity_offline_alert_threshold_seconds"
	// activityOfflineAlertRemindMinutesKey 配置文件中 custom.normal 下
	// 「持续离线时的重复提醒间隔（分钟，0 表示只提醒一次）」的 key 名。
	activityOfflineAlertRemindMinutesKey = "activity_offline_alert_remind_minutes"
	// workflowLogRetentionDaysKey 配置文件中 custom.normal 下
	// 「wf_activity_logs / wf_node_logs 运行日志保留天数」的 key 名。
	workflowLogRetentionDaysKey = "workflow_log_retention_days"

	DefaultTimeout = 60 * time.Second

	DefaultListenAddr = ":8686"

	// DefaultRootChainPoolMaxVersions 每条根链默认保留的最大版本实例数。
	DefaultRootChainPoolMaxVersions = 5
	// DefaultRootChainPoolTTLMinutes 非在线版本默认最长存活时间（分钟）。
	DefaultRootChainPoolTTLMinutes = 30
	// DefaultRootChainBroadcastEnabled 是否默认启用跨副本根链失效广播。
	// 默认 true 以保证多副本部署下发布能即时全量生效；
	// 单机部署可显式设为 false，避免创建无谓的 Redis 订阅与后台协程。
	DefaultRootChainBroadcastEnabled = true
	// DefaultActivityOfflineAlertEnabled 是否默认启用 Activity 离线告警（总开关）。
	DefaultActivityOfflineAlertEnabled = true
	// DefaultActivityOfflineAlertThresholdSec 判定 Activity 离线所需的心跳中断时长（秒）。
	// worker 每 10s 上报一次心跳，默认 60s（连续 6 次没收到即判定离线）。
	DefaultActivityOfflineAlertThresholdSec = 60
	// DefaultActivityOfflineAlertRemindMinutes 持续离线时的重复提醒间隔（分钟），默认一天一次。
	// 0 表示只在首次判定时提醒一次。
	DefaultActivityOfflineAlertRemindMinutes = 24 * 60
	// DefaultWorkflowLogRetentionDays 未配置日志保留天数时的默认值（半年）。
	DefaultWorkflowLogRetentionDays = 180
	// MinWorkflowLogRetentionDays 日志保留天数的下限（小于该值按 10 天处理）。
	MinWorkflowLogRetentionDays = 10
)

type ReturnValue struct {
	Name  string `json:"name,omitempty"`
	Label string `json:"label,omitempty"`
	Key   string `json:"key,omitempty"`
	Type  string `json:"type,omitempty"`
}
type NodeConfigArgument struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	Value       string `json:"value"`
	Required    bool   `json:"required"`
	Policy      string `json:"policy"`
	Description string `json:"description"`
}
type NodeConfigOverrideArgument struct {
	Private bool   `json:"private"`
	Src     string `json:"src"`
	Value   string `json:"value"`
}

type NodeConfigResponse struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Type   string `json:"type"`
	Source string `json:"source"`
	Ref    string `json:"ref"`
	Value  string `json:"value"`
}

// candidateConfigPaths 默认配置文件候选路径（按顺序尝试，存在即用）。
// 1) 可执行文件同级的 config/app.yaml
// 2) 可执行文件同级的 workflow/etc/app.yaml
// 3) 当前工作目录下的 config/app.yaml
// 4) 当前工作目录下的 workflow/etc/app.yaml
var candidateConfigPaths = []string{
	"config/app.yaml",
	"workflow/etc/app.yaml",
}

// AppConfig 应用启动配置，从 startupcfg 解析结果中提取。
type AppConfig struct {
	// DBDsn MySQL 连接串（由 startupcfg.MysqlConfig.DatasourceName() 生成）
	DBDsn string
	// ListenAddr HTTP 监听地址（由 custom.normal.host_port.host + port 拼接）
	ListenAddr string
	// FeishuAlertWebhook 飞书告警机器人 Webhook 地址（由 custom.normal.feishu_alert_webhook 读取）
	FeishuAlertWebhook string
	// MysqlLogRetentionDays 数据保留天数（由 custom.normal.retention_days 读取，缺省默认 7）
	MysqlLogRetentionDays int
	// RootChainPoolMaxVersions 每条根链在 rulego 引擎池中最多保留的版本实例数量。
	// 0 表示不按数量限制，仅按存活时间清理（最终只剩在线版本）。
	// 缺省 DefaultRootChainPoolMaxVersions。
	RootChainPoolMaxVersions int
	// RootChainPoolTTLMinutes 非在线版本在引擎池中的最长存活时间（分钟），
	// 多出的版本按发布时间先后顺序错峰清理（每间隔该时长清理一个）。
	// 0 表示不按时间限制，仅按数量维持（超出即立即清理）。
	// 缺省 DefaultRootChainPoolTTLMinutes。
	RootChainPoolTTLMinutes int
	// RootChainBroadcastEnabled 是否启用跨副本根链失效广播（Redis pub/sub）。
	// 多副本部署需开启，否则只有收到发布请求的副本会切到新版本；
	// 单机部署可关闭以省去订阅开销。缺省 DefaultRootChainBroadcastEnabled。
	RootChainBroadcastEnabled bool
	// ActivityOfflineAlertEnabled 是否启用 Activity 离线告警（总开关）。
	// 关闭后即使环境开启了告警也不再发送。缺省 DefaultActivityOfflineAlertEnabled。
	ActivityOfflineAlertEnabled bool
	// ActivityOfflineAlertThresholdSec 判定 Activity 离线所需的心跳中断时长（秒）。
	// 缺省 DefaultActivityOfflineAlertThresholdSec。
	ActivityOfflineAlertThresholdSec int
	// ActivityOfflineAlertRemindMinutes 持续离线时的重复提醒间隔（分钟），0 = 只提醒一次。
	// 缺省 DefaultActivityOfflineAlertRemindMinutes。
	ActivityOfflineAlertRemindMinutes int
	// WorkflowLogRetentionDays wf_activity_logs / wf_node_logs 运行日志保留天数（天）。
	// 未配置默认 180（半年），配置 < 10 按 10 处理。
	WorkflowLogRetentionDays int
}

// rootChainCachePolicy 根链缓存相关策略（进程内只加载一次）。
var (
	rootChainCacheOnce sync.Once
	// poolMaxVersions 每条根链最多保留的版本实例数量。
	poolMaxVersions = DefaultRootChainPoolMaxVersions
	// poolTTLMinutes 非在线版本最长存活时间（分钟）。
	poolTTLMinutes = DefaultRootChainPoolTTLMinutes
	// broadcastEnabled 是否启用跨副本失效广播。
	broadcastEnabled = DefaultRootChainBroadcastEnabled
)

// Activity 离线告警策略（进程内只加载一次）。
var (
	offlineAlertOnce sync.Once
	// offlineAlertEnabled 是否启用离线告警（总开关）。
	offlineAlertEnabled = DefaultActivityOfflineAlertEnabled
	// offlineAlertThresholdSec 判定离线所需的心跳中断时长（秒）。
	offlineAlertThresholdSec = DefaultActivityOfflineAlertThresholdSec
	// offlineAlertRemindMinutes 持续离线的重复提醒间隔（分钟）。
	offlineAlertRemindMinutes = DefaultActivityOfflineAlertRemindMinutes
)

// loadRootChainCachePolicy 加载根链缓存相关策略（只执行一次）。
func loadRootChainCachePolicy() {
	if cfg, err := Load(); err == nil && cfg != nil {
		poolMaxVersions = cfg.RootChainPoolMaxVersions
		poolTTLMinutes = cfg.RootChainPoolTTLMinutes
		broadcastEnabled = cfg.RootChainBroadcastEnabled
	}
}

// loadOfflineAlertPolicy 加载 Activity 离线告警策略（只执行一次）。
func loadOfflineAlertPolicy() {
	if cfg, err := Load(); err == nil && cfg != nil {
		offlineAlertEnabled = cfg.ActivityOfflineAlertEnabled
		offlineAlertThresholdSec = cfg.ActivityOfflineAlertThresholdSec
		offlineAlertRemindMinutes = cfg.ActivityOfflineAlertRemindMinutes
	}
}

// GetRootChainPoolPolicy 返回根链 rulego 引擎池的清理策略：
//   - maxVersions：每条根链最多保留的版本实例数量（0=不限制数量，仅按时间清理）；
//   - ttlMinutes：非在线版本最长存活时间（分钟，0=不限制时间，仅按数量清理）。
//
// 首次调用时加载配置文件并缓存结果；加载失败则使用默认值。
// 注意：配置在进程内只读取一次，修改 app.yaml 需重启进程生效。
func GetRootChainPoolPolicy() (maxVersions int, ttlMinutes int) {
	rootChainCacheOnce.Do(loadRootChainCachePolicy)
	return poolMaxVersions, poolTTLMinutes
}

// GetRootChainBroadcastEnabled 返回是否启用跨副本根链失效广播（Redis pub/sub）。
// 多副本部署需开启；单机部署可关闭（false）以避免创建无谓的 Redis 订阅与后台协程。
// 首次调用时加载配置文件并缓存结果；加载失败则使用默认值。
// 注意：配置在进程内只读取一次，修改 app.yaml 需重启进程生效。
func GetRootChainBroadcastEnabled() bool {
	rootChainCacheOnce.Do(loadRootChainCachePolicy)
	return broadcastEnabled
}

// GetActivityOfflineAlertPolicy 返回 Activity 离线告警策略：
//   - enabled：总开关，关闭后即使环境开启了告警也不发送；
//   - thresholdSec：心跳中断超过该秒数判定为离线；
//   - remindMinutes：持续离线时的重复提醒间隔（分钟，0 = 只提醒一次）。
//
// 首次调用时加载配置文件并缓存结果；加载失败则使用默认值。
// 注意：配置在进程内只读取一次，修改 app.yaml 需重启进程生效。
func GetActivityOfflineAlertPolicy() (enabled bool, thresholdSec int, remindMinutes int) {
	offlineAlertOnce.Do(loadOfflineAlertPolicy)
	return offlineAlertEnabled, offlineAlertThresholdSec, offlineAlertRemindMinutes
}

// 日志保留天数策略（进程内只加载一次）。
var (
	logRetentionOnce sync.Once
	logRetentionDays = DefaultWorkflowLogRetentionDays
)

// loadLogRetentionPolicy 加载日志保留天数（只执行一次）。
func loadLogRetentionPolicy() {
	if cfg, err := Load(); err == nil && cfg != nil {
		d := cfg.WorkflowLogRetentionDays
		if d < MinWorkflowLogRetentionDays {
			d = MinWorkflowLogRetentionDays
		}
		logRetentionDays = d
	}
}

// GetWorkflowLogRetentionDays 返回 activity/node 运行日志的保留天数：
//   - 未配置：默认半年（DefaultWorkflowLogRetentionDays = 180）
//   - 配置 < 10：按 10 天处理（MinWorkflowLogRetentionDays）
//   - 配置 >= 10：按配置值
//
// 首次调用时加载配置文件并缓存结果；加载失败则使用默认值。
// 注意：配置在进程内只读取一次，修改 app.yaml 需重启进程生效。
func GetWorkflowLogRetentionDays() int {
	logRetentionOnce.Do(loadLogRetentionPolicy)
	return logRetentionDays
}

// Load 通过 startupcfg 从配置文件加载应用配置。
// 未指定 path 时，依次尝试 CONFIG_PATH 环境变量、可执行文件同级的 config/app.yaml，
// 以及当前工作目录下的 config/app.yaml。文件不存在返回错误。
func Load(path ...string) (*AppConfig, error) {
	p, err := resolvePath(path...)
	if err != nil {
		return nil, err
	}

	// 设置敏感信息解密 key（AES-ECB）。全局仅允许设置一次。
	if err := initSecretHandler(); err != nil {
		return nil, err
	}

	startCfg, err := startupcfg.NewStartupForYamlFile(p)
	if err != nil {
		return nil, err
	}

	cfg := &AppConfig{}

	// 从 mysql 配置生成 DSN：优先取 mysql_connect，否则取第一个
	if mc, ok := startCfg.Mysql[mysqlConnectName]; ok && mc != nil {
		cfg.DBDsn = mc.DatasourceName()
	} else {
		for _, mc := range startCfg.Mysql {
			if mc != nil {
				cfg.DBDsn = mc.DatasourceName()
				break
			}
		}
	}

	// 从 custom.normal.host_port 解析监听地址：host + port
	if hp, ok := startCfg.Custom[hostPortKey]; ok {
		cfg.ListenAddr = hostPortToAddr(hp)
	}

	// 从 custom.normal.feishu_alert_webhook 读取飞书告警机器人地址
	cfg.FeishuAlertWebhook = customNormalString(startCfg.Custom, feishuAlertWebhookKey)

	// 从 custom.normal.retention_days 读取数据保留天数，缺省默认 7
	cfg.MysqlLogRetentionDays = customNormalInt(startCfg.Custom, mysqlLogRetentionDaysKey, 7)
	// 引擎池清理策略：此处 0 是【有意义的显式取值】（数量0=仅按时间清理，时间0=仅按数量清理），
	// 因此用允许 0 的读取方式，不能复用 customNormalInt（它会把 0 当成无效值回退默认）。
	cfg.RootChainPoolMaxVersions = customNormalIntAllowZero(startCfg.Custom, rootChainPoolMaxVersionsKey, DefaultRootChainPoolMaxVersions)
	cfg.RootChainPoolTTLMinutes = customNormalIntAllowZero(startCfg.Custom, rootChainPoolTTLMinutesKey, DefaultRootChainPoolTTLMinutes)
	cfg.RootChainBroadcastEnabled = customNormalBool(startCfg.Custom, rootChainBroadcastEnabledKey, DefaultRootChainBroadcastEnabled)
	// Activity 离线告警
	cfg.ActivityOfflineAlertEnabled = customNormalBool(startCfg.Custom, activityOfflineAlertEnabledKey, DefaultActivityOfflineAlertEnabled)
	cfg.ActivityOfflineAlertThresholdSec = customNormalInt(startCfg.Custom, activityOfflineAlertThresholdSecKey, DefaultActivityOfflineAlertThresholdSec)
	// 此处 0 是【有效语义】（只提醒一次），用允许 0 的读取方式
	cfg.ActivityOfflineAlertRemindMinutes = customNormalIntAllowZero(startCfg.Custom, activityOfflineAlertRemindMinutesKey, DefaultActivityOfflineAlertRemindMinutes)

	// 日志保留天数：未配置默认半年；此处 0 是有意义的显式值（用户可显式配 0，但最终会被
	// GetWorkflowLogRetentionDays 兜底为最小值 10），故用允许 0 的读取方式。
	cfg.WorkflowLogRetentionDays = customNormalIntAllowZero(startCfg.Custom, workflowLogRetentionDaysKey, DefaultWorkflowLogRetentionDays)

	return cfg, nil
}

// customNormalString 从 custom.normal 段读取字符串配置项。
// startCfg.Custom 形如 {"normal":{"host_port":{...},"feishu_alert_webhook":"..."}}，
// 找不到或类型不符时返回空串。
func customNormalString(custom map[string]interface{}, key string) string {
	normal, ok := custom[normalKey]
	if !ok {
		return ""
	}
	nm, ok := normal.(map[string]interface{})
	if !ok {
		return ""
	}
	if v, ok := nm[key].(string); ok {
		return v
	}
	return ""
}

// customNormalIntAllowZero 与 customNormalInt 类似，但允许显式配置 0：
// 仅当 key 不存在或值无法转换为整数时才返回 def；
// 显式配置为 0（或负数按 0 计）时返回 0。
// 用于「0 本身是有效语义」的配置项（如不限制数量 / 不限制时间）。
func customNormalIntAllowZero(custom map[string]interface{}, key string, def int) int {
	normal, ok := custom[normalKey]
	if !ok {
		return def
	}
	nm, ok := normal.(map[string]interface{})
	if !ok {
		return def
	}
	v, ok := nm[key]
	if !ok {
		return def
	}
	n, err := conv.Convert[int64](v)
	if err != nil || n < 0 {
		return def
	}
	return int(n)
}

// customNormalBool 从 custom.normal 段读取布尔配置项。
// 支持 bool、整数（非 0 为真）及常见字符串写法（true/1/yes/y/on）。
// 仅当 key 不存在或值无法识别时才返回 def。
func customNormalBool(custom map[string]interface{}, key string, def bool) bool {
	normal, ok := custom[normalKey]
	if !ok {
		return def
	}
	nm, ok := normal.(map[string]interface{})
	if !ok {
		return def
	}
	v, ok := nm[key]
	if !ok {
		return def
	}
	switch val := v.(type) {
	case bool:
		return val
	case string:
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "true", "1", "yes", "y", "on":
			return true
		case "false", "0", "no", "n", "off":
			return false
		}
		return def
	default:
		if n, ok2 := conv.Int64(v); ok2 {
			return n != 0
		}
		return def
	}
}

// customNormalInt 从 custom.normal 段读取整数配置项。
// 找不到、类型不符或值 <= 0 时返回默认值 def。
func customNormalInt(custom map[string]interface{}, key string, def int) int {
	normal, ok := custom[normalKey]
	if !ok {
		return def
	}
	nm, ok := normal.(map[string]interface{})
	if !ok {
		return def
	}
	v, ok := nm[key]
	if !ok {
		return def
	}
	n, err := conv.Convert[int64](v)
	if err != nil || n <= 0 {
		return def
	}
	return int(n)
}

// secretHandlerOnce 保证敏感信息解密 handler 全局仅初始化一次
// （startupcfg.SetDefaultEncryptedHandler 重复调用会返回 "decryptFunc has set" 错误）。
var secretHandlerOnce sync.Once

// initSecretHandler 初始化敏感信息解密 key。
// key 取自环境变量 CONFIG_SECRET_KEY，为空时使用空 key（密文无法解密时
// MysqlConfig.Password() 会回退返回原始串）。
func initSecretHandler() error {
	var initErr error
	secretHandlerOnce.Do(func() {
		key := os.Getenv("CONFIG_SECRET_KEY")
		if err := startupcfg.SetDefaultEncryptedHandler(key); err != nil {
			initErr = err
		}
	})
	return initErr
}

// hostPortToAddr 将 custom.normal.host_port（host + port）拼接为 host:port 地址。
// hp 为 yaml 反序列化后的 map[string]interface{}，形如 {"host":"0.0.0.0","port":8686}。
func hostPortToAddr(hp interface{}) string {
	m, ok := hp.(map[string]interface{})
	if !ok {
		return ""
	}
	host := conv.String(m["host"])
	port := conv.String(m["port"])
	if host == "" && port == "" {
		return ""
	}
	if host == "" {
		host = "0.0.0.0"
	}
	return host + ":" + port
}

// resolvePath 解析配置文件的真实路径。
// 优先级：显式 path > CONFIG_PATH 环境变量 > 多个候选默认路径（存在即用）。
func resolvePath(path ...string) (string, error) {
	if len(path) > 0 && path[0] != "" {
		return path[0], nil
	}
	// 1. 优先使用 CONFIG_PATH 环境变量
	if p := os.Getenv("CONFIG_PATH"); p != "" {
		return p, nil
	}
	// 2. 依次尝试候选路径：可执行文件同级 与 当前工作目录下各候选目录
	var bases []string
	if exe, err := os.Executable(); err == nil {
		bases = append(bases, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		bases = append(bases, wd)
	}
	for _, base := range bases {
		for _, rel := range candidateConfigPaths {
			p := filepath.Join(base, rel)
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
		}
	}
	// 3. 都不存在时返回首个候选（相对当前工作目录），由调用方报错
	return candidateConfigPaths[0], nil
}
