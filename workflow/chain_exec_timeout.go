package workflow

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// 根链最长执行时间（秒）：在编排页根链设置里配置，保存在 DSL 的 ruleChain.additionalInfo 下，
// 发布快照只要带 dsl_json 就自动携带，无需新增表字段。未配置时按默认值执行。
const (
	// ChainExecTimeoutDSLKey 根链最长执行时间在 DSL ruleChain.additionalInfo 中的存放键
	ChainExecTimeoutDSLKey = "exec_timeout_seconds"
	// DefaultChainExecTimeoutSeconds 未配置时的默认最长执行时间（秒）
	DefaultChainExecTimeoutSeconds = 3600
	// MaxChainExecTimeoutSeconds 允许配置的最长执行时间上限（秒），即 1 天
	MaxChainExecTimeoutSeconds = 86400
)

// ValidateChainExecTimeoutSeconds 校验根链最长执行时间：0 表示未配置（按默认值），
// 其余必须在 1 ~ MaxChainExecTimeoutSeconds 之间。
func ValidateChainExecTimeoutSeconds(seconds int) error {
	if seconds == 0 {
		return nil
	}
	if seconds < 0 || seconds > MaxChainExecTimeoutSeconds {
		return fmt.Errorf("最长执行时间必须是 1 ~ %d 之间的整数秒，当前为 %d", MaxChainExecTimeoutSeconds, seconds)
	}
	return nil
}

// ChainExecTimeoutSeconds 从 DSL 的 ruleChain.additionalInfo 读取根链最长执行时间（秒）。
// 未配置、格式不对或超出范围时返回默认值 DefaultChainExecTimeoutSeconds，保证旧链和旧发布版本行为不变。
func ChainExecTimeoutSeconds(additionalInfo map[string]interface{}) int {
	if additionalInfo == nil {
		return DefaultChainExecTimeoutSeconds
	}
	seconds, ok := toWholeSeconds(additionalInfo[ChainExecTimeoutDSLKey])
	if !ok || seconds <= 0 || seconds > MaxChainExecTimeoutSeconds {
		return DefaultChainExecTimeoutSeconds
	}
	return seconds
}

// ChainExecTimeout 同 ChainExecTimeoutSeconds，返回 time.Duration。
func ChainExecTimeout(additionalInfo map[string]interface{}) time.Duration {
	return time.Duration(ChainExecTimeoutSeconds(additionalInfo)) * time.Second
}

// toWholeSeconds 把 additionalInfo 里的值转成整数秒：DSL 反序列化后数字是 float64，
// 组装阶段写入的是 int，也兼容字符串。带小数的值视为非法。
func toWholeSeconds(v interface{}) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if x != math.Trunc(x) || x > math.MaxInt32 || x < math.MinInt32 {
			return 0, false
		}
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}
