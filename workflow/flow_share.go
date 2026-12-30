package workflow

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// FlowSharePayload 流程执行路径查看页（/flow-view）分享 token 的载荷。字段名缩写以缩短 URL。
type FlowSharePayload struct {
	Project string `json:"p"`
	ChainID string `json:"c"`
	TraceID string `json:"t,omitempty"`
	// ExpiresAt 过期时间（Unix 秒）
	ExpiresAt int64 `json:"e"`
}

// FlowShareSign 计算分享 token 的签名段，body 为 token 的载荷段。
func FlowShareSign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// SignFlowShareToken 用项目的 secret_key 签发分享 token。
func SignFlowShareToken(p FlowSharePayload, secret string) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("marshal share payload: %w", err)
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + FlowShareSign(secret, body), nil
}

// FlowImageURL 生成流程执行截图的地址，免登录可直接 GET，返回 PNG。
// chainID 为根链 ID（如 R000007，不是 ChainKey）；traceID 为空时只有流程图，没有执行路径；ttl 为地址有效期。
// 地址里的 token 能查看该根链每次执行的入参和返回值，不要写进日志或公开。
func (l *WfLogic) FlowImageURL(chainID, traceID string, ttl time.Duration) (string, error) {
	if l.DomainName == "" || l.Project == "" || l.ApiToken == "" {
		return "", fmt.Errorf("domain, project, apiToken is empty")
	}
	if chainID == "" {
		return "", fmt.Errorf("chain_id is empty")
	}
	if ttl <= 0 {
		return "", fmt.Errorf("ttl must be positive")
	}
	token, err := SignFlowShareToken(FlowSharePayload{
		Project: l.Project, ChainID: chainID, ExpiresAt: time.Now().Add(ttl).Unix(),
	}, l.ApiToken)
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("chain_id", chainID)
	q.Set("project", l.Project)
	q.Set("share", token)
	if traceID != "" {
		q.Set("trace_id", traceID)
	}
	return strings.TrimRight(l.DomainName, "/") + "/api/flow-view/image?" + q.Encode(), nil
}
