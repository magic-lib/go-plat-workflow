package workflow

import (
	"encoding/json"
	"testing"
	"time"
)

// TestValidateChainExecTimeoutSeconds 验证最长执行时间的取值范围：0 表示未配置，1~86400 合法，其余报错。
func TestValidateChainExecTimeoutSeconds(t *testing.T) {
	cases := []struct {
		seconds int
		wantErr bool
	}{
		{0, false},
		{1, false},
		{3600, false},
		{MaxChainExecTimeoutSeconds, false},
		{-1, true},
		{MaxChainExecTimeoutSeconds + 1, true},
	}
	for _, c := range cases {
		err := ValidateChainExecTimeoutSeconds(c.seconds)
		if (err != nil) != c.wantErr {
			t.Errorf("seconds=%d: wantErr=%v, got err=%v", c.seconds, c.wantErr, err)
		}
	}
}

// TestChainExecTimeoutSeconds 验证从 additionalInfo 读取最长执行时间：读到合法值就用它，
// 没有配置、格式不对或超出范围时回退到默认 3600 秒。
func TestChainExecTimeoutSeconds(t *testing.T) {
	cases := []struct {
		name string
		info map[string]interface{}
		want int
	}{
		{"nil 信息", nil, DefaultChainExecTimeoutSeconds},
		{"未配置", map[string]interface{}{"root_responses": []int{}}, DefaultChainExecTimeoutSeconds},
		{"组装阶段写入的 int", map[string]interface{}{ChainExecTimeoutDSLKey: 120}, 120},
		{"反序列化后的 float64", map[string]interface{}{ChainExecTimeoutDSLKey: float64(600)}, 600},
		{"字符串", map[string]interface{}{ChainExecTimeoutDSLKey: " 90 "}, 90},
		{"带小数", map[string]interface{}{ChainExecTimeoutDSLKey: 1.5}, DefaultChainExecTimeoutSeconds},
		{"0", map[string]interface{}{ChainExecTimeoutDSLKey: 0}, DefaultChainExecTimeoutSeconds},
		{"负数", map[string]interface{}{ChainExecTimeoutDSLKey: -5}, DefaultChainExecTimeoutSeconds},
		{"超过上限", map[string]interface{}{ChainExecTimeoutDSLKey: MaxChainExecTimeoutSeconds + 1}, DefaultChainExecTimeoutSeconds},
		{"非数字", map[string]interface{}{ChainExecTimeoutDSLKey: "abc"}, DefaultChainExecTimeoutSeconds},
	}
	for _, c := range cases {
		if got := ChainExecTimeoutSeconds(c.info); got != c.want {
			t.Errorf("%s: want %d, got %d", c.name, c.want, got)
		}
	}
}

// TestChainExecTimeoutFromDSLJSON 验证保存到 dsl_json 后再反序列化（发布版本执行走的就是这条路径）仍能读到配置。
func TestChainExecTimeoutFromDSLJSON(t *testing.T) {
	raw := `{"ruleChain":{"id":"R1","root":true,"additionalInfo":{"exec_timeout_seconds":300}}}`
	var doc struct {
		RuleChain struct {
			AdditionalInfo map[string]interface{} `json:"additionalInfo"`
		} `json:"ruleChain"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := ChainExecTimeout(doc.RuleChain.AdditionalInfo); got != 300*time.Second {
		t.Fatalf("want 300s, got %s", got)
	}
}
