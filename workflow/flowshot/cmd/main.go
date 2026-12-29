// Package main 流程执行路径截图服务入口，独立部署，供流程服务的 /api/flow-view/image 调用。
//
// 环境变量:
//
//	FLOW_VIEW_BASE_URL 流程服务的内网地址，如 http://workflow:8686（必填）
//	LISTEN_ADDR        监听地址，默认 :8687
//	TZ                 图片上执行时间的时区，镜像默认 Africa/Lusaka
package main

import (
	"net/http"
	"os"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/magic-lib/go-plat-workflow/workflow/flowshot"
)

func main() {
	baseURL := os.Getenv("FLOW_VIEW_BASE_URL")
	handler, err := flowshot.NewHandler(baseURL)
	if err != nil {
		log.Fatal().Err(err).Msg("环境变量 FLOW_VIEW_BASE_URL 不正确")
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8687"
	}
	log.Info().Str("addr", addr).Str("flow_view_base_url", baseURL).Msg("flowshot server starting")
	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal().Err(err).Msg("server failed")
	}
}
