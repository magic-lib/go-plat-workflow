package config

import (
	"os"
	"path/filepath"
	"testing"
)

const testYaml = `
mysql:
  mysql_connect:
    address: 127.0.0.1:3306
    username: u
    database: workflow
custom:
  normal:
    host_port:
      host: 0.0.0.0
      port: 9999
    feishu_alert_webhook: https://example.test/hook
    mysql_log_retention_days: 3
    workflow_log_retention_days: 25
    root_chain_pool_max_versions: 0
    root_chain_pool_ttl_minutes: 45
    root_chain_broadcast_enabled: false
    activity_offline_alert_enabled: false
    activity_offline_alert_threshold_seconds: 90
    activity_offline_alert_remind_minutes: 0
`

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// custom.normal 下的每个配置项都要读到配置值，而不是退回默认值。
func TestLoadCustomNormal(t *testing.T) {
	cfg, err := Load(writeConfig(t, testYaml))
	if err != nil {
		t.Fatal(err)
	}
	want := AppConfig{
		DBDsn:                 cfg.DBDsn,
		ListenAddr:            "0.0.0.0:9999",
		FeishuAlertWebhook:    "https://example.test/hook",
		MysqlLogRetentionDays: 3,
		// 0 是有效值，不能退回默认
		RootChainPoolMaxVersions:         0,
		RootChainPoolTTLMinutes:          45,
		ActivityOfflineAlertThresholdSec: 90,
		WorkflowLogRetentionDays:         25,
	}
	if *cfg != want {
		t.Fatalf("got  %+v\nwant %+v", *cfg, want)
	}
}

func TestLoadCustomNormalDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, "custom:\n  normal:\n    host_port:\n      port: 9999\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := AppConfig{
		ListenAddr:                        "0.0.0.0:9999",
		MysqlLogRetentionDays:             7,
		RootChainPoolMaxVersions:          DefaultRootChainPoolMaxVersions,
		RootChainPoolTTLMinutes:           DefaultRootChainPoolTTLMinutes,
		RootChainBroadcastEnabled:         DefaultRootChainBroadcastEnabled,
		ActivityOfflineAlertEnabled:       DefaultActivityOfflineAlertEnabled,
		ActivityOfflineAlertThresholdSec:  DefaultActivityOfflineAlertThresholdSec,
		ActivityOfflineAlertRemindMinutes: DefaultActivityOfflineAlertRemindMinutes,
		WorkflowLogRetentionDays:          DefaultWorkflowLogRetentionDays,
	}
	if *cfg != want {
		t.Fatalf("got  %+v\nwant %+v", *cfg, want)
	}
}

// 用 -f 指定的配置文件，日志保留、引擎池、离线告警也要读同一份，且优先于 CONFIG_PATH。
func TestSetPathAppliesToPolicies(t *testing.T) {
	t.Setenv("CONFIG_PATH", writeConfig(t, "custom:\n  normal:\n    workflow_log_retention_days: 50\n"))
	SetPath(writeConfig(t, testYaml))
	t.Cleanup(func() { SetPath("") })

	if d := GetWorkflowLogRetentionDays(); d != 25 {
		t.Errorf("retention days = %d, want 25", d)
	}
	if n, ttl := GetRootChainPoolPolicy(); n != 0 || ttl != 45 {
		t.Errorf("pool policy = %d, %d, want 0, 45", n, ttl)
	}
	if GetRootChainBroadcastEnabled() {
		t.Error("broadcast should be disabled")
	}
	if on, sec, remind := GetActivityOfflineAlertPolicy(); on || sec != 90 || remind != 0 {
		t.Errorf("offline alert = %v, %d, %d, want false, 90, 0", on, sec, remind)
	}
}
