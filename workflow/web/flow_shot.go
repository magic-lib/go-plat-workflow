package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// flowShotTimeout 调用截图服务的最长耗时，含在截图服务排队的时间
const flowShotTimeout = 60 * time.Second

// flowShotBaseURL 截图服务（workflow/flowshot）的内网地址，如 http://flowshot:8687；为空表示未部署，图片由 dot 生成
func flowShotBaseURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("WF_FLOW_SHOT_URL")), "/")
}

// fetchFlowShot 调用截图服务，得到 /flow-view 页面的 PNG 截图。query 为图片接口收到的参数，由截图服务带到页面上。
func fetchFlowShot(ctx context.Context, baseURL string, query url.Values) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, flowShotTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/shot?"+query.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("截图服务地址: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// 错误里带完整地址，含分享 token，只保留原因
		if ue, ok := err.(*url.Error); ok {
			err = ue.Err
		}
		return nil, fmt.Errorf("调用截图服务: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取截图: %w", err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		return nil, fmt.Errorf("截图服务返回 %d: %.200s", resp.StatusCode, body)
	}
	return body, nil
}
