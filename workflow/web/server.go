// Package web 提供 Workflow 管理 Web 界面和 REST API。
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-utils/id-generator/id"
	"github.com/magic-lib/go-plat-utils/logs"
	"github.com/magic-lib/go-plat-utils/utils/httputil"
	"github.com/magic-lib/go-plat-utils/utils/httputil/param"
	"github.com/magic-lib/go-plat-workflow/workflow/config"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/service"
	"github.com/rulego/rulego/api/types"
)

//go:embed index.html orch.html flow_view.html assets
var webAssets embed.FS

// WebServer 工作流管理 Web 服务。
type WebServer struct {
	svc              *service.WorkflowService
	collector        *workflow.ActivityCollector
	mux              *http.ServeMux
	logCleanupCancel context.CancelFunc
	mqWarmupCancel   context.CancelFunc
	// httpSrv ListenAndServe 启动的 HTTP 服务，Shutdown 时先停止接收新请求并等待在途请求（含正在执行的流程）结束
	httpSrvMu sync.Mutex
	httpSrv   *http.Server
}

type signRequest struct {
	Sign      string `json:"sign"`
	Timestamp int64  `json:"timestamp"`
}

// NewWebServer 创建 Web 服务实例。
// 活动日志/心跳收集器会定时扫描系统中所有项目×环境的 EnvConfig，
// 自动为每个配置了 Redis 的环境建立监听任务；配置被移除时对应任务自动关闭。
func NewWebServer(db *gorm.DB) (*WebServer, error) {
	svc, err := service.NewWorkflowService(db)
	if err != nil {
		return nil, err
	}

	ws := &WebServer{svc: svc, mux: http.NewServeMux()}

	// 启动活动日志/心跳收集器（自动发现各环境 Redis 配置）。
	// 同时传入 svc 作为「已发布 activity」查询器，启用 Activity 离线告警：
	// 仅对【已发布上线】且【所在环境开启了告警】的 activity 做离线判定。
	ws.collector = workflow.NewActivityCollectorWithAlert(svc.ActivityLogRepo(), svc.NodeLogRepo(), svc, svc)
	// 按所连数据库设置收集权归属方：多套服务配置了同一个 Redis 时只有一方消费日志，避免互相抢
	ws.collector.SetOwner(collectorOwnerID(db))
	ws.collector.Start()

	// 后台预热各环境的 MQ 连接并定时保活，避免进程启动后首次调用 Activity 现场建连（跨地域时多出数秒）
	ws.startMQWarmup()

	// 启动每日运行日志清理（按保留天数删除过期日志）
	ws.startLogCleanup()

	ws.registerRoutes()
	return ws, nil
}

// Handler 返回 HTTP Handler（外层包上 /api JSON 压缩与鉴权中间件）。
func (ws *WebServer) Handler() http.Handler {
	return apiGzipMiddleware(ws.authMiddleware(ws.mux))
}

// Shutdown 关闭工作流引擎与收集器，释放资源。
func (ws *WebServer) Shutdown(ctx context.Context) error {
	// 先停止 HTTP 服务：不再接收新请求，等待在途请求（含正在执行的根链）处理完，最长到 ctx 截止
	ws.httpSrvMu.Lock()
	srv := ws.httpSrv
	ws.httpSrvMu.Unlock()
	if srv != nil {
		if err := srv.Shutdown(ctx); err != nil {
			log.Warn().Err(err).Msg("http server shutdown: in-flight requests not finished before deadline")
		}
	}
	// 再等后台执行的流程（no_wait 调用）结束，与上面共用同一个截止时间；须在停止收集器和引擎之前
	if ws.svc != nil {
		if err := ws.svc.WaitBackgroundFlows(ctx); err != nil {
			log.Warn().Err(err).Msg("background flows not finished before deadline")
		}
	}
	if ws.collector != nil {
		ws.collector.Stop()
	}
	if ws.logCleanupCancel != nil {
		ws.logCleanupCancel()
	}
	if ws.mqWarmupCancel != nil {
		ws.mqWarmupCancel()
	}
	if ws.svc == nil {
		return nil
	}
	return ws.svc.Shutdown(ctx)
}

// startMQWarmup 后台预热全部环境的 MQ worker，之后每 service.MQKeepaliveInterval 保活一次；
// Shutdown 时通过 context 取消停止。预热失败只记日志，不影响服务启动。
func (ws *WebServer) startMQWarmup() {
	ctx, cancel := context.WithCancel(context.Background())
	ws.mqWarmupCancel = cancel
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Msgf("mq warmup goroutine panic recovered: %v", r)
			}
		}()
		ws.svc.WarmupMQWorkers(ctx)
		ticker := time.NewTicker(service.MQKeepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ws.svc.KeepaliveMQWorkers(ctx)
			}
		}
	}()
}

// warmupEnvMQWorker 异步预热单个环境的 MQ worker（保存环境配置后调用），失败只记日志。
func (ws *WebServer) warmupEnvMQWorker(project, envName string) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Msgf("mq env warmup goroutine panic recovered: %v", r)
			}
		}()
		_ = ws.svc.WarmupEnvMQWorker(context.Background(), project, envName)
	}()
}

// startLogCleanup 启动每日运行日志清理任务：按配置的保留天数删除 wf_activity_logs /
// wf_node_logs 中过期的运行日志，避免日志表无限增长。任务在启动后延迟 1 分钟执行一次，
// 之后每天执行一次；进程退出（Shutdown）时通过 context 取消停止。
func (ws *WebServer) startLogCleanup() {
	ctx, cancel := context.WithCancel(context.Background())
	ws.logCleanupCancel = cancel
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Msgf("log cleanup goroutine panic recovered: %v", r)
			}
		}()
		// 启动后稍延迟执行一次，避免与启动期其他任务争用资源
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		ws.runLogCleanupOnce(ctx)
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ws.runLogCleanupOnce(ctx)
			}
		}
	}()
}

// maxLogRetentionDays 项目日志保留天数上限（10 年）。
const maxLogRetentionDays = 3650

// runLogCleanupOnce 执行一次日志清理：项目配置了保留天数的按项目，其余按全局配置。
func (ws *WebServer) runLogCleanupOnce(ctx context.Context) {
	if ws.svc == nil {
		return
	}
	ws.svc.CleanupExpiredLogs(ctx, config.GetWorkflowLogRetentionDays())
}

func (ws *WebServer) registerRoutes() {
	// 静态页面
	ws.mux.HandleFunc("/", ws.serveIndex)
	// 子链编排独立页面
	ws.mux.HandleFunc("GET /orch", ws.serveOrch)
	// 流程执行路径查看页（独立精简页，只显示流程图与 trace 执行路径，便于嵌入其它页面）
	ws.mux.HandleFunc("GET /flow-view", ws.serveFlowView)
	// 流程执行路径查看页的只读分享：登录后生成分享链接；凭分享 token 免登录取数
	ws.mux.HandleFunc("POST /api/flow-view/share", ws.handleCreateFlowShare)
	ws.mux.HandleFunc("GET /api/flow-view/shared", ws.handleGetFlowShare)
	// 登录态下取画图用的链结构（按 trace 执行的版本）
	ws.mux.HandleFunc("GET /api/flow-view/chain", ws.handleGetFlowChain)
	// 凭分享 token 生成流程执行路径图片（PNG/SVG），供业务后台调用后保存
	ws.mux.HandleFunc("GET /api/flow-view/image", ws.handleFlowShareImage)
	// 公共静态资源（CSS / JS）
	ws.mux.HandleFunc("GET /assets/", ws.serveAssets)

	// 健康检查
	ws.mux.HandleFunc("GET /api/health", ws.handleHealth)

	// 构建版本（git commit id），供前端 console.log 直观确认版本是否更新
	ws.mux.HandleFunc("GET /api/version", ws.handleVersion)

	// 登录 / 登出 / 当前用户
	ws.mux.HandleFunc("POST /api/login", ws.handleLogin)
	ws.mux.HandleFunc("GET /api/login/options", ws.handleLoginOptions)
	ws.mux.HandleFunc("GET /api/login/feishu", ws.handleFeishuLogin)
	ws.mux.HandleFunc("GET "+feishuCallbackPath, ws.handleFeishuCallback)
	ws.mux.HandleFunc("POST /api/logout", ws.handleLogout)
	ws.mux.HandleFunc("GET /api/me", ws.handleMe)
	ws.mux.HandleFunc("POST /api/me/password", ws.handleChangeMyPassword)
	ws.mux.HandleFunc("GET /api/me/feishu/bind", ws.handleBindFeishu)

	// 系统设置（仅 admin）
	ws.mux.HandleFunc("GET /api/system-settings", ws.handleGetSystemSettings)
	ws.mux.HandleFunc("PUT /api/system-settings", ws.handleSaveSystemSettings)

	// 用户管理（仅 admin）
	ws.mux.HandleFunc("GET /api/users", ws.handleListUsers)
	ws.mux.HandleFunc("POST /api/users", ws.handleCreateUser)
	ws.mux.HandleFunc("PUT /api/users/{user_id}", ws.handleUpdateUser)
	ws.mux.HandleFunc("DELETE /api/users/{user_id}", ws.handleDeleteUser)
	ws.mux.HandleFunc("POST /api/users/{user_id}/projects", ws.handleBindUserProject)

	// Projects API（无需 project 参数）
	ws.mux.HandleFunc("GET /api/projects", ws.handleListProjects)
	ws.mux.HandleFunc("POST /api/projects", ws.handleCreateProject)
	ws.mux.HandleFunc("PUT /api/projects/{project}", ws.handleUpdateProject)
	ws.mux.HandleFunc("DELETE /api/projects/{project}", ws.handleDeleteProject)
	// 对外配置查询（需传入项目密钥，返回环境配置 + 可执行 RootChains 列表）
	ws.mux.HandleFunc("POST /api/projects/{project}/config", ws.handleGetProjectConfig)
	// 项目密钥管理（仅 admin）：列出/新增/删除项目的多个访问密钥
	ws.mux.HandleFunc("GET /api/projects/{project}/secrets", ws.handleListProjectSecrets)
	ws.mux.HandleFunc("POST /api/projects/{project}/secrets", ws.handleCreateProjectSecret)
	ws.mux.HandleFunc("DELETE /api/projects/{project}/secrets", ws.handleDeleteProjectSecret)

	// Nodes API（project 通过查询参数 ?project=xxx 传入）
	ws.mux.HandleFunc("GET /api/nodes", ws.handleListNodes)
	ws.mux.HandleFunc("POST /api/nodes", ws.handleCreateNode)
	ws.mux.HandleFunc("GET /api/nodes/{node_id}", ws.handleGetNode)
	ws.mux.HandleFunc("PUT /api/nodes/{node_id}", ws.handleUpdateNode)
	ws.mux.HandleFunc("DELETE /api/nodes/{node_id}", ws.handleDeleteNode)
	// 单节点测试（MQ 分布式执行）
	ws.mux.HandleFunc("POST /api/nodes/{node_id}/test", ws.handleTestNode)
	ws.mux.HandleFunc("GET /api/nodes/{node_id}/test-records", ws.handleListNodeTestRecords)
	// node 运行日志（收集器落库 wf_node_logs，记录每个 node 执行时的入参与返回值）
	ws.mux.HandleFunc("GET /api/nodes/{node_id}/logs", limitLogQuery(ws.handleListNodeLogs))
	ws.mux.HandleFunc("DELETE /api/node-test-records/{record_id}", ws.handleDeleteNodeTestRecord)
	ws.mux.HandleFunc("DELETE /api/nodes/{node_id}/test-records", ws.handleClearNodeTestRecords)

	// SubChains API
	ws.mux.HandleFunc("GET /api/sub-chains", ws.handleListSubChains)
	ws.mux.HandleFunc("POST /api/sub-chains", ws.handleCreateSubChain)
	ws.mux.HandleFunc("GET /api/sub-chains/{chain_id}", ws.handleGetSubChain)
	ws.mux.HandleFunc("GET /api/sub-chains/{chain_id}/call-signature", ws.handleGetSubChainCallSignature)
	ws.mux.HandleFunc("PUT /api/sub-chains/{chain_id}", ws.handleUpdateSubChain)
	ws.mux.HandleFunc("DELETE /api/sub-chains/{chain_id}", ws.handleDeleteSubChain)
	// SubChains 编排构建（创建时 chain_id 自动生成）
	ws.mux.HandleFunc("POST /api/sub-chains/build", ws.handleBuildSubChain)
	ws.mux.HandleFunc("PUT /api/sub-chains/{chain_id}/build", ws.handleUpdateSubChainBuild)
	ws.mux.HandleFunc("POST /api/sub-chains/{chain_id}/execute", ws.handleExecuteSubChain)

	// RootChains API
	ws.mux.HandleFunc("GET /api/root-chains", ws.handleListRootChains)
	ws.mux.HandleFunc("GET /api/root-chains/{chain_id}", ws.handleGetRootChain)
	ws.mux.HandleFunc("POST /api/root-chains", ws.handleSaveRootChain)
	ws.mux.HandleFunc("POST /api/root-chains/create", ws.handleCreateRootChain)
	ws.mux.HandleFunc("DELETE /api/root-chains/{chain_id}", ws.handleDeleteRootChain)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/copy", ws.handleCopyRootChain)

	// RootChains 发布与回滚
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/import-dsl", ws.handleImportDraftDSL)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/publish", ws.handlePublishRootChain)
	ws.mux.HandleFunc("GET /api/root-chains/{chain_id}/releases", ws.handleListRootChainReleases)
	ws.mux.HandleFunc("GET /api/root-chains/{chain_id}/call-signature", ws.handleGetRootChainCallSignature)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/rollback", ws.handleRollbackRootChain)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/set-current", ws.handleSetCurrentRelease)
	ws.mux.HandleFunc("DELETE /api/root-chains/{chain_id}/releases/{version}", ws.handleDeleteRootChainRelease)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/releases/batch-delete", ws.handleBatchDeleteRootChainReleases)
	ws.mux.HandleFunc("GET /api/root-chains/{chain_id}/releases/{version}/edit", ws.handleGetReleaseForEdit)
	ws.mux.HandleFunc("PUT /api/root-chains/{chain_id}/releases/{version}", ws.handleUpdateRelease)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/releases/{version}/publish", ws.handlePublishEditedRelease)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/releases/{version}/finish-editing", ws.handleFinishReleaseEditing)
	ws.mux.HandleFunc("POST /api/root-chains/{chain_id}/releases/{version}/stable", ws.handleSetRootChainReleaseStable)
	ws.mux.HandleFunc("GET /api/releases/current", ws.handleListCurrentReleases)

	ws.mux.HandleFunc("POST /api/workflow/execute", ws.handleExecuteWorkflow)

	// 对外调用：按 project + chain_key 执行发布在线的根链
	ws.mux.HandleFunc("POST "+workflow.ProjectWorkflowInvoke, ws.handleInvokeWorkflow)
	// 对外 Redis 配置查询（需传入项目密钥 + 环境名，返回该环境 Redis 配置）
	ws.mux.HandleFunc("POST "+workflow.ProjectRedisCfgPath, ws.handleGetProjectRedisConfig)

	// EnvConfig API（项目级环境配置：环境变量 / Redis / MySQL）
	ws.mux.HandleFunc("GET /api/env-configs", ws.handleListEnvConfigs)
	ws.mux.HandleFunc("POST /api/env-configs", ws.handleSaveEnvConfig)
	ws.mux.HandleFunc("GET /api/env-configs/{env_name}", ws.handleGetEnvConfig)
	ws.mux.HandleFunc("DELETE /api/env-configs/{env_name}", ws.handleDeleteEnvConfig)
	// Redis 连通性探测（用页面上填写/保存的配置试连一下，不落库）
	ws.mux.HandleFunc("POST /api/env-configs/test-redis", ws.handleTestEnvRedis)
	// Activity 离线告警诊断（排查「为什么没告警」：监控集合 / 心跳数据是否为空）
	ws.mux.HandleFunc("GET /api/offline-alert/status", ws.handleOfflineAlertStatus)

	// 公共可选值（供多个 Activity 参数引用，project 通过 ?project= 传入）
	ws.mux.HandleFunc("GET /api/option-sets", ws.handleListOptionSets)
	ws.mux.HandleFunc("POST /api/option-sets", ws.handleCreateOptionSet)
	ws.mux.HandleFunc("PUT /api/option-sets/{key}", ws.handleUpdateOptionSet)
	ws.mux.HandleFunc("DELETE /api/option-sets/{key}", ws.handleDeleteOptionSet)
	// Activity API（activity 模板管理，project 通过 ?project= 传入）
	ws.mux.HandleFunc("GET /api/activities", ws.handleListActivities)
	ws.mux.HandleFunc("POST /api/activities", ws.handleCreateActivity)
	ws.mux.HandleFunc("GET /api/activities/{activity_id}", ws.handleGetActivity)
	ws.mux.HandleFunc("PUT /api/activities/{activity_id}", ws.handleUpdateActivity)
	ws.mux.HandleFunc("DELETE /api/activities/{activity_id}", ws.handleDeleteActivity)
	// Activity 测试（MQ 分布式执行）
	ws.mux.HandleFunc("POST /api/activities/{activity_id}/test", ws.handleTestActivity)
	ws.mux.HandleFunc("GET /api/activities/{activity_id}/test-records", ws.handleListActivityTestRecords)
	ws.mux.HandleFunc("DELETE /api/activity-test-records/{record_id}", ws.handleDeleteActivityTestRecord)
	// Activity 执行日志（收集器落库，支持按字段搜索）
	ws.mux.HandleFunc("GET /api/activities/{activity_id}/logs", limitLogQuery(ws.handleListActivityLogs))
	// 跨 Activity 日志查询（不限定单个 activity，按 trace_id 等字段查询全项目执行日志）
	ws.mux.HandleFunc("GET /api/activity-logs", limitLogQuery(ws.handleListActivityLogsGlobal))
	// 跨 Node 日志查询（按 trace_id 等字段全局查询 node 运行日志）
	ws.mux.HandleFunc("GET /api/node-logs", limitLogQuery(ws.handleListNodeLogsGlobal))
	// 节点 Mock：随机函数列表、按配置预览样例（草稿调试执行用）
	ws.mux.HandleFunc("GET /api/node-mock/funcs", ws.handleNodeMockFuncs)
	ws.mux.HandleFunc("POST /api/node-mock/preview", ws.handleNodeMockPreview)
	// Node 日志按天统计（每个 node 每日访问量与错误量），用于「统计」页柱状图
	ws.mux.HandleFunc("GET /api/node-logs/stats", limitLogQuery(ws.handleNodeLogStats))
	// 统计页概览：汇总卡片、根链执行统计、错误排行
	ws.mux.HandleFunc("GET /api/stats/overview", limitLogQuery(ws.handleStatsOverview))
}

// projectParam 从 URL query 中提取 project 参数，未传则返回空字符串。
func projectParam(r *http.Request) string {
	return strings.TrimSpace(r.URL.Query().Get("project"))
}

// onlyEnabledParam 从 URL query 中解析 only_enabled 参数，默认 false（返回全部，含禁用）。
// 仅当显式传 only_enabled=true 时才只返回启用状态的记录（用于编排选择时过滤禁用项）。
func onlyEnabledParam(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("only_enabled")), "true")
}

// ============================================================
// 静态页面
// ============================================================

func (ws *WebServer) serveIndex(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(webAssets, "index.html")
	if err != nil {
		http.Error(w, "index.html not found", http.StatusInternalServerError)
		return
	}
	writeStatic(w, r, "index.html", "text/html; charset=utf-8", data)
}

// serveOrch 返回子链编排独立页面（orch.html）
func (ws *WebServer) serveOrch(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(webAssets, "orch.html")
	if err != nil {
		http.Error(w, "orch.html not found", http.StatusInternalServerError)
		return
	}
	writeStatic(w, r, "orch.html", "text/html; charset=utf-8", data)
}

// serveFlowView 返回流程执行路径查看页（flow_view.html）：/flow-view?project=xx&chain_id=R000012&trace_id=xxx
// 独立精简页面，只渲染根链流程图并按 trace_id 高亮执行路径，便于嵌入其它页面。
func (ws *WebServer) serveFlowView(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(webAssets, "flow_view.html")
	if err != nil {
		http.Error(w, "flow_view.html not found", http.StatusInternalServerError)
		return
	}
	writeStatic(w, r, "flow_view.html", "text/html; charset=utf-8", data)
}

// serveAssets 返回公共静态资源（assets 目录下的 css/js 等）
// 开发期优先读取磁盘 assets/ 目录，便于改完前端无需重新编译即可热更新；
// 找不到文件时回退到编译期嵌入的 webAssets（生产兜底）。
func (ws *WebServer) serveAssets(w http.ResponseWriter, r *http.Request) {
	// /assets/xxx -> assets/xxx
	name := strings.TrimPrefix(r.URL.Path, "/assets/")
	if name == "" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}

	var data []byte
	var err error
	// 优先磁盘（相对可执行文件的工作目录）
	if d, e := os.ReadFile(filepath.Join("workflow", "web", "assets", name)); e == nil {
		data = d
	} else if d, e := os.ReadFile(filepath.Join("assets", name)); e == nil {
		data = d
	} else {
		// 回退 embed
		data, err = fs.ReadFile(webAssets, "assets/"+name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}

	contentType := "application/octet-stream"
	switch {
	case strings.HasSuffix(name, ".css"):
		contentType = "text/css; charset=utf-8"
	case strings.HasSuffix(name, ".js"):
		contentType = "application/javascript; charset=utf-8"
	case strings.HasSuffix(name, ".svg"):
		contentType = "image/svg+xml"
	}
	// 浏览器可缓存但每次回源校验（ETag，未变返回 304），前端改动立即生效；支持 gzip 压缩
	writeStatic(w, r, "assets/"+name, contentType, data)
}

// ============================================================
// Projects API
// ============================================================

func (ws *WebServer) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := ws.svc.ListProjects(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if projects == nil {
		projects = []*workflow.ProjectDef{}
	}
	// viewer 仅能看到被授权的项目
	if u := ws.currentUserSafe(r); u != nil && u.Role != "admin" {
		allowed, e := ws.svc.UserRepo().ListProjectsByUser(r.Context(), u.ID)
		if e != nil {
			writeError(w, http.StatusInternalServerError, e.Error())
			return
		}
		out := make([]*workflow.ProjectDef, 0, len(projects))
		allowedSet := make(map[string]struct{}, len(allowed))
		for _, p := range allowed {
			allowedSet[p] = struct{}{}
		}
		for _, p := range projects {
			if _, ok := allowedSet[p.Project]; ok {
				out = append(out, p)
			}
		}
		projects = out
	}
	writeJSON(w, http.StatusOK, projects)
}

// handleCreateProject 新建项目。任意登录用户均可创建；创建者自动绑定到该项目，
// 普通用户（viewer）创建后即可在自己的项目列表中看到并访问它。
func (ws *WebServer) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	u := ws.currentUserSafe(r)
	if u == nil {
		writeError(w, http.StatusUnauthorized, "未登录：缺少有效会话，请重新登录")
		return
	}
	var def workflow.ProjectDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if def.Project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if def.Status == 0 {
		def.Status = 1
	}
	if !checkLogRetentionDays(w, def.LogRetentionDays, u.Role == "admin") {
		return
	}
	def.CreatedBy = u.Username // 记录创建者，普通用户在已有项目列表中仅展示自己的项目
	if err := ws.svc.CreateProject(r.Context(), &def); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 创建者自动绑定到该项目（管理角色；admin 绑不绑定都不影响全项目可见）。
	if err := ws.svc.UserRepo().BindProject(r.Context(), u.ID, def.Project, "editor"); err != nil {
		writeError(w, http.StatusInternalServerError, "create project ok but bind owner failed: "+err.Error())
		return
	}
	log.Info().Str("project", def.Project).Uint("owner", u.ID).Msg("project created via web")
	writeJSON(w, http.StatusCreated, def)
}

func (ws *WebServer) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	if !ws.requireProjectAccess(w, r, project) {
		return
	}
	var def workflow.ProjectDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	def.Project = project
	if !checkLogRetentionDays(w, def.LogRetentionDays, ws.currentUserIsAdmin(r)) {
		return
	}
	if err := ws.svc.UpdateProject(r.Context(), &def); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Msg("project updated via web")
	writeJSON(w, http.StatusOK, def)
}

// checkLogRetentionDays 校验项目日志保留天数（nil 表示不修改）：改短会永久删除日志，只允许管理员设置。
func checkLogRetentionDays(w http.ResponseWriter, days *int, isAdmin bool) bool {
	if days == nil {
		return true
	}
	if !isAdmin {
		writeError(w, http.StatusForbidden, "只有管理员可以设置日志保留天数")
		return false
	}
	if *days != 0 && (*days < config.MinWorkflowLogRetentionDays || *days > maxLogRetentionDays) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("日志保留天数需在 %d 到 %d 之间，留空表示用全局配置",
			config.MinWorkflowLogRetentionDays, maxLogRetentionDays))
		return false
	}
	return true
}

func (ws *WebServer) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	if !ws.requireProjectAccess(w, r, project) {
		return
	}
	if err := ws.svc.DeleteProject(r.Context(), project); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Msg("project deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

// handleGetProjectConfig 对外配置查询：需传入正确的项目密钥，
// 返回项目下的环境配置与可执行的 RootChains 概要列表（不含 DSL 等敏感内容）。
// 鉴权方式：传 sign + timestamp 时间戳签名（不再接受直接传原始密钥）。
func (ws *WebServer) handleGetProjectConfig(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")

	req := new(signRequest)

	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if req.Sign == "" {
		writeError(w, http.StatusBadRequest, "key is required")
		return
	}
	if err := ws.svc.AuthProjectSecret(r.Context(), project, req.Sign, req.Timestamp); err != nil {
		writeJSON(w, http.StatusOK, &httputil.CommResponse{
			Code:    http.StatusUnauthorized,
			Message: err.Error(),
		})
		return
	}

	cfg, err := ws.svc.GetProjectConfig(r.Context(), project)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// handleGetProjectRedisConfig 对外接口：按项目 + 环境名查询该环境的 Redis 配置。
// 使用 secret_key 鉴权（与 /config 一致），返回 EnvConfig.RedisConfig。
func (ws *WebServer) handleGetProjectRedisConfig(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	envName := r.PathValue("env")

	signReq := new(signRequest)

	if err := param.NewParam().Parse(r, signReq); err != nil {
		writeJSON(w, http.StatusOK, &httputil.CommResponse{
			Code:    http.StatusBadRequest,
			Message: "invalid json: " + err.Error(),
		})
		return
	}

	if project == "" || envName == "" {
		writeJSON(w, http.StatusOK, &httputil.CommResponse{
			Code:    http.StatusBadRequest,
			Message: "project or env is required",
		})
		return
	}
	if signReq.Sign == "" {
		writeJSON(w, http.StatusOK, &httputil.CommResponse{
			Code:    http.StatusBadRequest,
			Message: "sign is required",
		})
		return
	}

	if err := ws.svc.AuthProjectSecret(r.Context(), project, signReq.Sign, signReq.Timestamp); err != nil {
		writeJSON(w, http.StatusOK, &httputil.CommResponse{
			Code:    http.StatusUnauthorized,
			Message: err.Error(),
		})
		return
	}

	cfg, err := ws.svc.GetProjectRedisConfig(r.Context(), project, envName)
	if err != nil {
		writeJSON(w, http.StatusOK, &httputil.CommResponse{
			Code:    http.StatusUnauthorized,
			Message: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, &httputil.CommResponse{
		Data: cfg,
	})
}

// requireAdmin 已在 auth.go 中定义（返回 *models.UserModel，nil 表示校验失败并已写出错误响应）。

// handleListProjectSecrets 列出项目下所有密钥（含备注）。
func (ws *WebServer) handleListProjectSecrets(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	if ws.requireAdmin(w, r) == nil {
		return
	}
	secrets, err := ws.svc.ListProjectSecrets(r.Context(), project)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if secrets == nil {
		secrets = []*workflow.SecretKeyItem{}
	}
	writeJSON(w, http.StatusOK, secrets)
}

// handleCreateProjectSecret 为项目新增密钥（密钥明文 + 备注）。
func (ws *WebServer) handleCreateProjectSecret(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	if ws.requireAdmin(w, r) == nil {
		return
	}
	var req struct {
		SecretKey string `json:"secret_key"`
		Remark    string `json:"remark"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if err := ws.svc.CreateProjectSecret(r.Context(), project, req.SecretKey, req.Remark); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	log.Info().Str("project", project).Msg("project secret created via web")
	writeJSON(w, http.StatusCreated, map[string]string{"message": "created"})
}

// handleDeleteProjectSecret 删除项目下指定密钥（按明文匹配）。
func (ws *WebServer) handleDeleteProjectSecret(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	if ws.requireAdmin(w, r) == nil {
		return
	}
	var req struct {
		SecretKey string `json:"secret_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if err := ws.svc.DeleteProjectSecret(r.Context(), project, req.SecretKey); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	log.Info().Str("project", project).Msg("project secret deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

// ============================================================
// 健康检查
// ============================================================

func (ws *WebServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// gitCommitID 构建时由 main 包注入（读取 Dockerfile 生成的 /app/git_commit_id）。
// 为空表示本地开发未注入版本信息。
var gitCommitID string

// SetGitCommitID 由 main 包在启动时注入构建版本号。
func SetGitCommitID(id string) {
	gitCommitID = id
}

// GetGitCommitID 返回当前构建版本号（供其它包使用）。
func GetGitCommitID() string {
	return gitCommitID
}

// handleVersion 返回构建版本（git commit id），供前端在 console.log 直观确认版本是否更新。
func (ws *WebServer) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"git_commit_id": gitCommitID})
}

// ============================================================
// Nodes API
// ============================================================

func (ws *WebServer) handleListNodes(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	isAdmin := ws.currentUserIsAdmin(r)
	nodes, err := ws.svc.ListNodes(r.Context(), project, r.URL.Query().Get("namespace"), r.URL.Query().Get("tag"), onlyEnabledParam(r), isAdmin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if nodes == nil {
		nodes = []*workflow.NodeDef{}
	}
	// 注入每个 node 内各 activity 的心跳存活信息（按所选环境隔离），供前端聚合显示。
	// 未选择具体环境时不注入：跨环境聚合会产生误导性结果，前端也不展示。
	env := r.URL.Query().Get("env")
	if ws.collector != nil && env != "" {
		for _, n := range nodes {
			acts := extractNodeActivities(n.Configuration)
			if len(acts) == 0 {
				continue
			}
			hbs := make([]*workflow.NodeActivityHeartbeat, 0, len(acts))
			for _, a := range acts {
				ratio, count := ws.collector.HeartbeatRatio(project, env, a.ActNamespace, a.ActName)
				hbs = append(hbs, &workflow.NodeActivityHeartbeat{
					ActNamespace: a.ActNamespace,
					ActName:      a.ActName,
					Ratio:        ratio,
					Count:        count,
				})
			}
			n.NodeHeartbeats = hbs
		}
	}

	// 列表仅用于展示与标记（node_id / name / type / kind / tags / status / namespace /
	// published_in_root_chain / published_root_chains / has_switch_condition / node_heartbeats），
	// 自带的 configuration / additional_info / params / outputs 体积较大，跨多节点时成倍放大
	// 网络传输量。默认直接置空瘦身；编辑(Edit)与测试(Test)需要全量时通过
	// GET /api/nodes/{node_id} 单条获取。
	//
	// 但编排页(Orchestrate)依赖节点定义的完整 configuration（路由条件、参数/返回值下拉等），
	// 因此提供 full=true 参数返回完整列表，供编排页使用以避免读取被置空的字段报错。
	full := r.URL.Query().Get("full") == "true"
	if full {
		// 编排页据此把设置了可选值的参数渲染成下拉
		if err := ws.svc.FillNodeParamOptions(r.Context(), project, nodes); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		for _, n := range nodes {
			// 裁掉前先提取参数 / 返回值定义的摘要，列表据此展示参数数、返回值数及悬停明细
			n.ParamBriefs = workflow.NodeFieldBriefs(n.Params)
			n.OutputBriefs = workflow.NodeFieldBriefs(n.Outputs)
			n.Configuration = nil
			n.AdditionalInfo = nil
			n.Params = nil
			n.Outputs = nil
		}
	}

	writeJSON(w, http.StatusOK, nodes)
}

// nodeActivityRef 描述 node 配置中引用的一个 activity（命名空间 + 名称）。
type nodeActivityRef struct {
	ActNamespace string
	ActName      string
}

// extractNodeActivities 从节点配置中解析出该节点编排引用的所有 activity。
// 兼容多种历史/现结构：node_config.activities（二维数组）、node_config.stages（二维数组）、
// 扁平 activities 数组（mode 忽略，全部当作串行）、node_config.act_namespace+act_name（单 activity 回退）。
func extractNodeActivities(cfgJSON json.RawMessage) []nodeActivityRef {
	if len(cfgJSON) == 0 {
		return nil
	}
	var cfg struct {
		NodeConfig struct {
			Activities [][]struct {
				ActNamespace string `json:"act_namespace"`
				ActName      string `json:"act_name"`
			} `json:"activities"`
			Stages [][]struct {
				ActNamespace string `json:"act_namespace"`
				ActName      string `json:"act_name"`
			} `json:"stages"`
			ActNamespace string `json:"act_namespace"`
			ActName      string `json:"act_name"`
		} `json:"node_config"`
		Activities []struct {
			ActNamespace string `json:"act_namespace"`
			ActName      string `json:"act_name"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(cfgJSON, &cfg); err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []nodeActivityRef
	add := func(ns, nm string) {
		if ns == "" || nm == "" {
			return
		}
		key := ns + "|" + nm
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, nodeActivityRef{ActNamespace: ns, ActName: nm})
	}
	if len(cfg.NodeConfig.Activities) > 0 {
		for _, stage := range cfg.NodeConfig.Activities {
			for _, a := range stage {
				add(a.ActNamespace, a.ActName)
			}
		}
	} else if len(cfg.NodeConfig.Stages) > 0 {
		for _, stage := range cfg.NodeConfig.Stages {
			for _, a := range stage {
				add(a.ActNamespace, a.ActName)
			}
		}
	} else if len(cfg.Activities) > 0 {
		for _, a := range cfg.Activities {
			add(a.ActNamespace, a.ActName)
		}
	} else if cfg.NodeConfig.ActNamespace != "" && cfg.NodeConfig.ActName != "" {
		add(cfg.NodeConfig.ActNamespace, cfg.NodeConfig.ActName)
	}
	return out
}

func (ws *WebServer) handleCreateNode(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var def workflow.NodeDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	// NodeID 为空时由仓储层先插入再按自增主键回写编号（RegisterNode 后回填到 def）
	def.Project = project
	if def.Status == 0 {
		def.Status = 1
	}
	if err := ws.svc.RegisterNode(r.Context(), &def); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("node_id", def.NodeID).Msg("node created via web")
	writeJSON(w, http.StatusCreated, def)
}

func (ws *WebServer) handleGetNode(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	nodeID := r.PathValue("node_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	def, err := ws.svc.GetNode(r.Context(), project, nodeID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, def)
}

func (ws *WebServer) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	nodeID := r.PathValue("node_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var def workflow.NodeDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	def.Project = project
	def.NodeID = nodeID
	isAdmin := ws.currentUserIsAdmin(r)
	if err := ws.svc.UpdateNode(r.Context(), &def, isAdmin); err != nil {
		if errors.Is(err, workflow.ErrNodePublishedInRootChain) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("node_id", nodeID).Msg("node updated via web")
	writeJSON(w, http.StatusOK, def)
}

func (ws *WebServer) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	nodeID := r.PathValue("node_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	isAdmin := ws.currentUserIsAdmin(r)
	if err := ws.svc.DeleteNode(r.Context(), project, nodeID, isAdmin); err != nil {
		if errors.Is(err, workflow.ErrNodePublishedInRootChain) || errors.Is(err, workflow.ErrNodeReferencedBySubChain) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("node_id", nodeID).Msg("node deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

// ============================================================
// SubChains API
// ============================================================

func (ws *WebServer) handleListSubChains(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	chains, err := ws.svc.ListSubChains(r.Context(), project, onlyEnabledParam(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if chains == nil {
		chains = []*workflow.SubChainDef{}
	}
	writeJSON(w, http.StatusOK, chains)
}

func (ws *WebServer) handleCreateSubChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var def workflow.SubChainDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	// ChainID 为空时由仓储层先插入再按自增主键回写编号（RegisterSubChain 后回填到 def）
	def.Project = project
	if def.Status == 0 {
		def.Status = 1
	}
	if err := ws.svc.RegisterSubChain(r.Context(), &def); err != nil {
		writeSubChainSaveError(w, err)
		return
	}
	log.Info().Str("project", project).Str("chain_id", def.ChainID).Msg("sub chain created via web")
	writeJSON(w, http.StatusCreated, def)
}

func (ws *WebServer) handleGetSubChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	def, err := ws.svc.GetSubChain(r.Context(), project, chainID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, def)
}

// handleGetSubChainCallSignature 获取子链的调用签名（入参列表 + 返回值定义），
// 编排页把子链实例当作普通节点时据此生成参数配置与可引用的返回值字段。
func (ws *WebServer) handleGetSubChainCallSignature(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	sig, err := ws.svc.GetSubChainCallSignature(r.Context(), project, chainID)
	if err != nil {
		if errors.Is(err, workflow.ErrSubChainNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sig)
}

func (ws *WebServer) handleUpdateSubChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var def workflow.SubChainDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	def.Project = project
	def.ChainID = chainID
	confirmed := r.URL.Query().Get("confirm_published") == "1"
	if err := ws.svc.UpdateSubChainWithConfirm(r.Context(), &def, confirmed); err != nil {
		writeSubChainSaveError(w, err)
		return
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Msg("sub chain updated via web")
	writeJSON(w, http.StatusOK, def)
}

func (ws *WebServer) handleDeleteSubChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if err := ws.svc.DeleteSubChain(r.Context(), project, chainID); err != nil {
		if errors.Is(err, workflow.ErrSubChainReferencedByRootChain) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Msg("sub chain deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

// handleExecuteSubChain 测试执行子链：与根链测试执行一致，入参按「调用传入」参数包成流程上下文，
// 必须选择执行环境（运行数据打入对应 Redis），返回结构与根链测试执行相同。
// 子链按自身 ID 作为本次执行的链 ID，引擎池用独立 key，不影响根链里引用的同名子链实例。
func (ws *WebServer) handleExecuteSubChain(w http.ResponseWriter, r *http.Request) {
	var req executeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	if project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	req.Project = project
	req.ChainID = r.PathValue("chain_id")
	payloadMap, err := parsePayload(req.Payload)
	if err != nil {
		writeError(w, http.StatusBadRequest, "parse payload failed: "+err.Error())
		return
	}
	if req.EnvName == "" {
		writeError(w, http.StatusBadRequest, "env_name is required")
		return
	}
	if _, err := ws.svc.GetRedisConnect(r.Context(), req.Project, req.EnvName); err != nil {
		writeError(w, http.StatusBadRequest, "resolve redis config failed: "+err.Error())
		return
	}
	def, err := ws.svc.GetSubChain(r.Context(), req.Project, req.ChainID)
	if err != nil {
		writeError(w, http.StatusNotFound, "sub chain not found: "+err.Error())
		return
	}
	var ruleChain types.RuleChain
	if err := json.Unmarshal([]byte(def.DSLJSON), &ruleChain); err != nil {
		writeError(w, http.StatusInternalServerError, "parse sub chain dsl failed: "+err.Error())
		return
	}
	ws.executeTestChain(w, r, &req, &ruleChain, payloadMap, "subchain-test:"+req.Project+":"+req.ChainID, "")
}

// ============================================================
// RootChains API
// ============================================================

func (ws *WebServer) handleListRootChains(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	chains, err := ws.svc.ListRootChains(r.Context(), project)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if chains == nil {
		chains = []*workflow.RootChainDef{}
	}

	// 列表仅用于展示与标记（chain_id / chain_key / name / status / node_ids /
	// sub_chain_ids / connections_data / has_releases / effective_version / must_input_params），
	// 自带的 dsl_json 与各 override JSON 体积很大，跨多根链时成倍放大网络传输量。
	// 这里直接置空瘦身；Execute 与编排需要全量时通过 GET /api/root-chains/{chain_id} 单条获取。
	for _, c := range chains {
		c.DSLJSON = ""
		c.NodeParamOverrides = ""
		c.NodeSwitchOverrides = ""
		c.NodeNameOverrides = ""
		c.NodeCollapseOverrides = ""
		c.NodeMockOverrides = ""
		c.RootResponses = ""
	}

	writeJSON(w, http.StatusOK, chains)
}

// handleGetRootChain 单条获取根链完整定义（含 dsl_json / 各 override / root_responses 等大字段）。
// 列表接口为减小体积已不再返回这些字段，执行(Execute)与编排(Orchestrate)需要全量时调用本接口按 ID 拉取。
func (ws *WebServer) handleGetRootChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if chainID == "" {
		writeError(w, http.StatusBadRequest, "chain_id path parameter is required")
		return
	}
	chain, err := ws.svc.GetRootChain(r.Context(), project, chainID)
	if err != nil {
		if errors.Is(err, workflow.ErrRootChainNotFound) {
			writeError(w, http.StatusNotFound, "root chain not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, chain)
}

func (ws *WebServer) handleDeleteRootChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if err := ws.svc.DeleteRootChain(r.Context(), project, chainID); err != nil {
		if errors.Is(err, workflow.ErrRootChainHasReleases) {
			writeError(w, http.StatusConflict, "该根链存在发布记录，不允许删除")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Msg("root chain deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

func (ws *WebServer) handleSaveRootChain(w http.ResponseWriter, r *http.Request) {
	var req executeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	req.Project = project
	if req.Project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if req.ChainID == "" {
		writeError(w, http.StatusBadRequest, "ChainID is required")
		return
	}
	if err := workflow.ValidateChainExecTimeoutSeconds(req.ExecTimeoutSeconds); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	def, err := ws.svc.SaveRootChain(r.Context(), req.buildRequest())
	if err != nil {
		if errors.Is(err, workflow.ErrRootChainEditConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "root_chain_edit_conflict"})
			return
		}
		if errors.Is(err, workflow.ErrRootChainCycle) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "root_chain_cycle"})
			return
		}
		if errors.Is(err, workflow.ErrParamValueNotInOptions) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	log.Info().Str("project", def.Project).Str("chain_id", def.ChainID).Msg("root chain saved via web")
	writeJSON(w, http.StatusOK, def)
}

// handleCopyRootChain 复制根链：新建一条内容与原链草稿一致的根链（名称加「-副本」，不复制发布记录）。
// POST /api/root-chains/{chain_id}/copy?project=xxx
func (ws *WebServer) handleCopyRootChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	def, err := ws.svc.CopyRootChain(r.Context(), project, chainID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("from", chainID).Str("chain_id", def.ChainID).Msg("root chain copied via web")
	writeJSON(w, http.StatusOK, def)
}

// handleCreateRootChain 仅录入 Root Chain 基本信息（dsl 留空），用于编排前先建草稿记录
// POST /api/root-chains/create  body: { project, chain_key, name, description, status }
func (ws *WebServer) handleCreateRootChain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Project     string `json:"project"`
		ChainKey    string `json:"chain_key"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Status      int    `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	if project == "" {
		writeError(w, http.StatusBadRequest, "project required")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	def, err := ws.svc.CreateRootChain(r.Context(), project, strings.TrimSpace(req.ChainKey), strings.TrimSpace(req.Name), strings.TrimSpace(req.Description), req.Status)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", def.Project).Str("chain_id", def.ChainID).Msg("root chain created via web")
	writeJSON(w, http.StatusOK, def)
}

// ============================================================
// SubChains 编排构建
// ============================================================

type buildSubChainRequest struct {
	Project               string                            `json:"project"`
	ChainID               string                            `json:"chain_id"`
	ChainName             string                            `json:"chain_name"`
	Description           string                            `json:"description"`
	NodeIDs               []string                          `json:"node_ids"`
	SubChainIDs           []string                          `json:"sub_chain_ids"`
	Connections           []workflow.ConnectionDef          `json:"connections"`
	DebugMode             bool                              `json:"debug_mode"`
	NodeParamOverrides    map[string]map[string]interface{} `json:"node_param_overrides"`
	NodeSwitchOverrides   map[string]string                 `json:"node_switch_overrides"`
	NodeNameOverrides     map[string]string                 `json:"node_name_overrides"`
	NodeCollapseOverrides map[string]bool                   `json:"node_collapse_overrides"`
	ConfirmPublished      bool                              `json:"confirm_published"`
	RootResponses         []workflow.RootResponseItem       `json:"root_responses"`
}

func (r *buildSubChainRequest) toBuildRequest(project string) *workflow.BuildSubChainRequest {
	return &workflow.BuildSubChainRequest{
		Project:               project,
		ChainID:               r.ChainID,
		ChainName:             r.ChainName,
		Description:           r.Description,
		NodeIDs:               r.NodeIDs,
		SubChainIDs:           r.SubChainIDs,
		Connections:           r.Connections,
		DebugMode:             r.DebugMode,
		NodeParamOverrides:    r.NodeParamOverrides,
		NodeSwitchOverrides:   r.NodeSwitchOverrides,
		NodeNameOverrides:     r.NodeNameOverrides,
		NodeCollapseOverrides: r.NodeCollapseOverrides,
		ConfirmPublished:      r.ConfirmPublished,
		RootResponses:         r.RootResponses,
	}
}

// handleBuildSubChain 编排方式创建子链（chain_id 自动生成）。
func (ws *WebServer) handleBuildSubChain(w http.ResponseWriter, r *http.Request) {
	var req buildSubChainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	req.Project = project
	if req.Project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if req.ChainName == "" {
		writeError(w, http.StatusBadRequest, "chain_name is required")
		return
	}
	// chain_id 对应的子链已存在则更新，不存在则新增（避免重复点击保存时生成多条子链）
	def, err := ws.svc.SaveSubChainBuild(r.Context(), req.toBuildRequest(req.Project))
	if err != nil {
		writeSubChainSaveError(w, err)
		return
	}
	log.Info().Str("project", def.Project).Str("chain_id", def.ChainID).Msg("sub chain built via web")
	writeJSON(w, http.StatusOK, def)
}

// writeSubChainSaveError 子链保存失败：被已发布根链引用且未确认时返回 409 + code，前端据此弹确认框后带 confirm_published 重试。
func writeSubChainSaveError(w http.ResponseWriter, err error) {
	if errors.Is(err, workflow.ErrSubChainPublishedNeedConfirm) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "sub_chain_published"})
		return
	}
	if errors.Is(err, workflow.ErrSubChainReferencedByRootChain) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if errors.Is(err, workflow.ErrParamValueNotInOptions) || errors.Is(err, workflow.ErrSubChainCallsRootChain) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

// handleUpdateSubChainBuild 编排方式更新子链 DSL（保留原 chain_id）。
func (ws *WebServer) handleUpdateSubChainBuild(w http.ResponseWriter, r *http.Request) {
	chainID := r.PathValue("chain_id")
	var req buildSubChainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	req.Project = project
	if req.Project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if req.ChainName == "" {
		writeError(w, http.StatusBadRequest, "chain_name is required")
		return
	}
	req.ChainID = chainID
	// 子链已存在则更新，不存在则按该 chain_id 新增
	def, err := ws.svc.SaveSubChainBuild(r.Context(), req.toBuildRequest(req.Project))
	if err != nil {
		writeSubChainSaveError(w, err)
		return
	}
	log.Info().Str("project", def.Project).Str("chain_id", def.ChainID).Msg("sub chain re-built via web")
	writeJSON(w, http.StatusOK, def)
}

// ============================================================
// RootChains 发布与回滚
// ============================================================

func (ws *WebServer) handlePublishRootChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	release, err := ws.svc.PublishRootChain(r.Context(), project, chainID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Str("version", release.Version).Msg("root chain published via web")
	writeJSON(w, http.StatusOK, release)
}

func (ws *WebServer) handleListRootChainReleases(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	releases, err := ws.svc.ListRootChainReleases(r.Context(), project, chainID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if releases == nil {
		releases = []*workflow.RootChainReleaseDef{}
	}
	writeJSON(w, http.StatusOK, releases)
}

// handleGetRootChainCallSignature 获取根链当前发布版本的调用签名（入参列表 + 返回值定义），
// 编排页添加「调用根链节点」时据此生成参数配置与可引用的返回值字段。
func (ws *WebServer) handleGetRootChainCallSignature(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if chainID == "" {
		writeError(w, http.StatusBadRequest, "chain_id path parameter is required")
		return
	}
	sig, err := ws.svc.GetRootChainCallSignature(r.Context(), project, chainID)
	if err != nil {
		if errors.Is(err, workflow.ErrRootChainNotFound) || errors.Is(err, workflow.ErrReleaseNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sig)
}

type rollbackRequest struct {
	Version string `json:"version"`
}

func (ws *WebServer) handleRollbackRootChain(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var req rollbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if _, err := workflow.ParseReleaseVersion(req.Version); err != nil {
		writeError(w, http.StatusBadRequest, "invalid version")
		return
	}
	release, err := ws.svc.RollbackRootChain(r.Context(), project, chainID, req.Version)
	if err != nil {
		writeReleaseEditError(w, err)
		return
	}
	// 回滚成功需要失效 InvokeRootChain 的 DSL 缓存，否则线上仍走老版本。
	// 走 NotifyRootChainChanged：本地失效 + Redis pub/sub 广播，使多副本全部立即切换。
	// 注意：这里不直接清理引擎实例，由错峰回收策略（数量 + 存活时间）优雅移除。
	if oneRoot, gerr := ws.svc.GetRootChain(r.Context(), project, chainID); gerr == nil {
		ws.svc.NotifyRootChainChanged(project, oneRoot.ChainKey, "rollback")
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Str("version", req.Version).Msg("root chain rolled back via web")
	writeJSON(w, http.StatusOK, release)
}

func (ws *WebServer) handleListCurrentReleases(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	releases, err := ws.svc.ListCurrentReleases(r.Context(), project)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if releases == nil {
		releases = []*workflow.RootChainReleaseDef{}
	}

	// 该接口仅用于前端构建 chain_id->version 映射（标记各根链当前发布版本号），
	// 实际只用到 chain_id / version。每条 release 自带的 dsl_json 与各 override JSON
	// 体积很大，跨多根链时成倍放大网络传输量、拖慢加载。这里直接将这些字段置空瘦身。
	for _, r := range releases {
		r.DSLJSON = ""
		r.ConnectionsData = ""
		r.NodeParamOverrides = ""
		r.NodeSwitchOverrides = ""
		r.NodeNameOverrides = ""
		r.NodeCollapseOverrides = ""
		r.RootResponses = ""
	}

	writeJSON(w, http.StatusOK, releases)
}

func (ws *WebServer) handleSetCurrentRelease(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var req rollbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if _, err := workflow.ParseReleaseVersion(req.Version); err != nil {
		writeError(w, http.StatusBadRequest, "invalid version")
		return
	}
	release, err := ws.svc.SetCurrentRelease(r.Context(), project, chainID, req.Version)
	if err != nil {
		writeReleaseEditError(w, err)
		return
	}
	// 设为生效成功后同样需要失效 InvokeRootChain 的 DSL 缓存。
	// 走 NotifyRootChainChanged：本地失效 + Redis pub/sub 广播，使多副本全部立即切换。
	if oneRoot, gerr := ws.svc.GetRootChain(r.Context(), project, chainID); gerr == nil {
		ws.svc.NotifyRootChainChanged(project, oneRoot.ChainKey, "set_current")
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Str("version", req.Version).Msg("root chain current release set via web")
	writeJSON(w, http.StatusOK, release)
}

type setReleaseStableRequest struct {
	// Stable true 标记为稳定版本，false 取消
	Stable bool `json:"stable"`
	// Note 稳定版本备注（选填）
	Note string `json:"note"`
}

// handleSetRootChainReleaseStable 标记 / 取消发布版本为线上稳定版本。
func (ws *WebServer) handleSetRootChainReleaseStable(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	version, err := workflow.ParseReleaseVersion(r.PathValue("version"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid version")
		return
	}
	var req setReleaseStableRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	release, err := ws.svc.SetRootChainReleaseStable(r.Context(), project, chainID, version, req.Stable, req.Note)
	if err != nil {
		writeReleaseEditError(w, err)
		return
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Str("version", version).Bool("stable", req.Stable).Msg("root chain release stable flag set via web")
	writeJSON(w, http.StatusOK, release)
}

func (ws *WebServer) handleDeleteRootChainRelease(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	version, err := workflow.ParseReleaseVersion(r.PathValue("version"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid version")
		return
	}
	if err := ws.svc.DeleteRootChainRelease(r.Context(), project, chainID, version); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Str("version", version).Msg("root chain release deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

type batchDeleteReleasesRequest struct {
	Versions []string `json:"versions"`
}

// handleBatchDeleteRootChainReleases POST /api/root-chains/{chain_id}/releases/batch-delete
// 批量删除发布版本：全部成功或全部不删；含稳定版本或当前生效版本时返回 409，版本不存在返回 404。
func (ws *WebServer) handleBatchDeleteRootChainReleases(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	chainID := r.PathValue("chain_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var req batchDeleteReleasesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if len(req.Versions) == 0 {
		writeError(w, http.StatusBadRequest, "versions is required")
		return
	}
	for _, v := range req.Versions {
		if _, err := workflow.ParseReleaseVersion(v); err != nil {
			writeError(w, http.StatusBadRequest, "invalid version")
			return
		}
	}
	deleted, err := ws.svc.BatchDeleteRootChainReleases(r.Context(), project, chainID, req.Versions)
	if err != nil {
		switch {
		case errors.Is(err, workflow.ErrReleaseNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, workflow.ErrReleaseStable), errors.Is(err, workflow.ErrReleaseInUse), errors.Is(err, workflow.ErrReleaseHasChildren):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	log.Info().Str("project", project).Str("chain_id", chainID).Strs("versions", req.Versions).Msg("root chain releases batch deleted via web")
	writeJSON(w, http.StatusOK, map[string]any{"message": "deleted", "deleted": deleted})
}

// ============================================================
// Workflow 执行
// ============================================================

type executeRequest struct {
	Project               string                            `json:"project"`
	ChainID               string                            `json:"chain_id"`
	ChainKey              string                            `json:"chain_key"`
	ChainName             string                            `json:"chain_name"`
	Description           string                            `json:"description"`
	NodeIDs               []string                          `json:"node_ids"`
	TraceId               string                            `json:"trace_id"`
	SubChainIDs           []string                          `json:"sub_chain_ids"`
	Connections           []workflow.ConnectionDef          `json:"connections"`
	Payload               json.RawMessage                   `json:"payload"`
	DebugMode             bool                              `json:"debug_mode"`
	UseRelease            bool                              `json:"use_release"`
	EnvName               string                            `json:"env_name"`
	NodeParamOverrides    map[string]map[string]interface{} `json:"node_param_overrides"`
	NodeSwitchOverrides   map[string]string                 `json:"node_switch_overrides"`
	NodeNameOverrides     map[string]string                 `json:"node_name_overrides"`
	NodeCollapseOverrides map[string]bool                   `json:"node_collapse_overrides"`
	// RootResponses 根节点返回值定义（保存根链时提交，执行结束后据此生成返回结构）
	RootResponses []workflow.RootResponseItem `json:"root_responses"`
	// ExecTimeoutSeconds 根链最长执行时间（秒），0 表示未配置（按默认 3600 秒）
	ExecTimeoutSeconds int `json:"exec_timeout_seconds"`
	// NodeMockOverrides 每节点实例 Mock 配置（保存根链时提交，只存草稿）
	NodeMockOverrides map[string]*nodemock.Config `json:"node_mock_overrides"`
	// UseMock 草稿调试执行时是否使用节点 Mock（发布版本执行忽略）
	UseMock bool `json:"use_mock"`
	// ReleaseVersion 非空时执行该发布版本的快照（发布记录列表里的「测试」），不要求是当前生效版本
	ReleaseVersion string `json:"release_version"`
	// PublishVersionNo 编辑发布版本后发布时用户填写的新版本号（如 30.1），空则自动取下一个
	PublishVersionNo string `json:"publish_version_no"`
	// SaveAsEditing 编辑生效或稳定版本时点「保存」：生成的子版本为编辑中，还没有发布
	SaveAsEditing bool `json:"save_as_editing"`
	// BasePublishedAt 编排页打开发布版本时它的发布时间，提交时用来发现期间被其他人改过
	BasePublishedAt *time.Time `json:"base_published_at"`
	// BaseEditVersion 保存根链时带上打开时的 edit_version，用于乐观锁；不传则不校验（强制覆盖）
	BaseEditVersion *int `json:"base_edit_version"`
}

// buildRequest 编排页提交的根链内容，保存草稿和编辑发布版本共用。
func (req *executeRequest) buildRequest() *workflow.BuildRequest {
	return &workflow.BuildRequest{
		Project:               req.Project,
		ChainID:               req.ChainID,
		ChainKey:              req.ChainKey,
		ChainName:             req.ChainName,
		Description:           req.Description,
		NodeIDs:               req.NodeIDs,
		SubChainIDs:           req.SubChainIDs,
		Connections:           req.Connections,
		DebugMode:             req.DebugMode,
		NodeParamOverrides:    req.NodeParamOverrides,
		NodeSwitchOverrides:   req.NodeSwitchOverrides,
		NodeNameOverrides:     req.NodeNameOverrides,
		NodeCollapseOverrides: req.NodeCollapseOverrides,
		NodeMockOverrides:     req.NodeMockOverrides,
		RootResponses:         req.RootResponses,
		ExecTimeoutSeconds:    req.ExecTimeoutSeconds,
		BaseEditVersion:       req.BaseEditVersion,
	}
}

// parsePayload 将请求中的 payload 解析为 map。
// 兼容两种格式：JSON 对象（新）与 JSON 字符串包裹的 JSON 对象（旧）。
func parsePayload(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
		return map[string]any{}, nil
	}
	// 先尝试直接解析为对象
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err == nil {
		return m, nil
	}
	// 兼容旧格式：payload 是 JSON 字符串，先解出字符串再解析
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	if s == "" {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (ws *WebServer) handleExecuteWorkflow(w http.ResponseWriter, r *http.Request) {
	var req executeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	req.Project = project
	if req.Project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if req.ChainID == "" && req.ChainKey == "" {
		writeError(w, http.StatusBadRequest, "chain_id or chain_key is required")
		return
	}
	// 解析 payload（兼容 JSON 对象与旧版 JSON 字符串两种格式）
	payloadMap, err := parsePayload(req.Payload)
	if err != nil {
		writeError(w, http.StatusBadRequest, "parse payload failed: "+err.Error())
		return
	}
	// 执行环境为必填：后台执行时按环境将数据打入对应的 Redis（节点日志、Activity 结果等）
	if req.EnvName == "" {
		writeError(w, http.StatusBadRequest, "env_name is required")
		return
	}
	// 先校验执行环境的 Redis 配置可用（执行时按环境再次解析）
	if _, err := ws.svc.GetRedisConnect(r.Context(), req.Project, req.EnvName); err != nil {
		writeError(w, http.StatusBadRequest, "resolve redis config failed: "+err.Error())
		return
	}

	// 若仅提供了 ChainKey，先解析出真实的 ChainID（ChainID 与 ChainKey 均可用于调用主链）
	if req.ChainID == "" && req.ChainKey != "" {
		def, err := ws.svc.GetRootChainByKey(r.Context(), req.Project, req.ChainKey)
		if err != nil {
			writeError(w, http.StatusNotFound, "chain_key not found: "+err.Error())
			return
		}
		req.ChainID = def.ChainID
	}

	// 测试指定的发布版本：执行该版本的快照，节点 Mock 不生效，日志记录该版本号
	if req.ReleaseVersion != "" {
		ruleChain, releaseID, err := ws.loadReleaseChain(r.Context(), req.Project, req.ChainID, req.ReleaseVersion)
		if err != nil {
			if errors.Is(err, workflow.ErrReleaseNotFound) {
				writeError(w, http.StatusNotFound, fmt.Sprintf("发布版本 v%s 不存在或已删除", req.ReleaseVersion))
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		r = r.WithContext(nodemock.WithoutConfigs(r.Context()))
		ws.executeTestChain(w, r, &req, ruleChain, payloadMap, "release-test:"+req.Project+":"+releaseID, releaseID)
		return
	}

	// 生产模式：执行当前发布版本（忽略编排配置，使用发布快照）。
	// 与线上按 chain_key 调用（InvokeRootChain）走同一条路径：入参包成流程上下文（{{arguments.x}} 可取值），
	// 入参校验/过滤、嵌入子链加载与线上一致；引擎池按发布版本隔离，执行后不卸载，不影响线上实例。
	if req.UseRelease {
		def, err := ws.svc.GetRootChain(r.Context(), req.Project, req.ChainID)
		if err != nil {
			writeError(w, http.StatusNotFound, "root chain not found: "+err.Error())
			return
		}
		req.TraceId = id.GetUUID(req.TraceId)
		result, err := ws.svc.InvokeRootChain(r.Context(), req.Project, def.ChainKey, req.EnvName, req.TraceId, payloadMap, false)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"project":     req.Project,
			"chain_id":    req.ChainID,
			"trace_id":    req.TraceId,
			"result":      result,
			"use_release": true,
			"env_name":    req.EnvName,
		})
		return
	}

	// 草稿模式：按 ChainID 查 root chain DSL，解析后通过 ExecuteRootChainByID 执行
	def, err := ws.svc.GetRootChain(r.Context(), req.Project, req.ChainID)
	if err != nil {
		writeError(w, http.StatusNotFound, "root chain not found: "+err.Error())
		return
	}

	var ruleChain types.RuleChain
	if err := json.Unmarshal([]byte(def.DSLJSON), &ruleChain); err != nil {
		writeError(w, http.StatusInternalServerError, "parse root chain dsl failed: "+err.Error())
		return
	}

	// 调试执行打开「使用 Mock」：按草稿保存的节点 Mock 配置，开启的节点用 Mock 返回值代替真实执行（只影响本次草稿执行）
	if req.UseMock {
		mocks, err := nodemock.ParseConfigs(def.NodeMockOverrides)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		r = r.WithContext(nodemock.WithConfigs(r.Context(), ruleChain.RuleChain.ID, mocks))
	}

	ws.executeTestChain(w, r, &req, &ruleChain, payloadMap, "", "")
}

// loadReleaseChain 取指定发布版本的 DSL 快照与版本标识（形如 R000005@3）；版本不存在或已删除返回 workflow.ErrReleaseNotFound。
func (ws *WebServer) loadReleaseChain(ctx context.Context, project, chainID, version string) (*types.RuleChain, string, error) {
	release, err := ws.svc.GetRootChainRelease(ctx, project, chainID, version, false)
	if err != nil {
		return nil, "", fmt.Errorf("get release v%s: %w", version, err)
	}
	ruleChain := &types.RuleChain{}
	if err := json.Unmarshal([]byte(release.DSLJSON), ruleChain); err != nil {
		return nil, "", fmt.Errorf("parse release v%s dsl: %w", version, err)
	}
	return ruleChain, workflow.ReleaseID(release.ChainID, release.Version), nil
}

// executeTestChain 测试执行链 DSL（根链草稿、指定发布版本与子链测试共用），按环境把运行数据打入对应 Redis，
// 记录执行日志并返回统一结构（http_status / trace_id / result / env_name / error）。
// poolKey 非空时用作引擎池 key，与同 ID 的其它实例隔离；releaseID 非空表示执行的是该发布版本，写入节点日志。
func (ws *WebServer) executeTestChain(w http.ResponseWriter, r *http.Request, req *executeRequest, ruleChain *types.RuleChain, payloadMap map[string]any, poolKey, releaseID string) {
	req.TraceId = id.GetUUID(req.TraceId)
	startTime := time.Now().UnixMilli()
	result, err := ws.svc.ExecuteRootChainByID(r.Context(), ruleChain, payloadMap, req.Project, req.EnvName, req.TraceId, &rulegox.ActivityFlowConfig{
		UseCache:           false,
		IsAsync:            false,
		PoolKey:            poolKey,
		RootChainReleaseID: releaseID,
	})
	cost := time.Now().UnixMilli() - startTime

	logData := map[string]any{
		"project":       req.Project,
		"chain_id":      req.ChainID,
		"env":           req.EnvName,
		"trace_id":      req.TraceId,
		"cost_duration": cost,
		"request":       req,
		"response":      result,
	}
	logComm := logs.LogCommData{
		LogId:  req.TraceId,
		Path:   r.URL.Path,
		Method: r.Method,
	}

	if err != nil {
		engine.MysqlLogger.Error(&logs.LogData{
			LogCommData: logComm,
			Message:     []any{err.Error()},
		}, logData, map[string]any{
			"code": http.StatusInternalServerError,
		})

		writeJSON(w, http.StatusOK, map[string]interface{}{
			"http_status": http.StatusInternalServerError,
			"project":     req.Project,
			"chain_id":    req.ChainID,
			"trace_id":    req.TraceId,
			"result":      result,
			"env_name":    req.EnvName,
			"error":       err.Error(),
		})
		return
	}

	engine.MysqlLogger.Info(&logs.LogData{
		LogCommData: logComm,
	}, logData, map[string]any{
		"code": 0,
	})

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"http_status": http.StatusOK,
		"project":     req.Project,
		"chain_id":    req.ChainID,
		"trace_id":    req.TraceId,
		"result":      result,
		"env_name":    req.EnvName,
	})
}

// logInvokeDone 记录 no_wait 调用的后台流程执行结果（调用方已收到响应，只能通过日志查看）。
func logInvokeDone(path, method, project, envName, traceId string, req workflow.InvokeRequest, cost int64, result any, err error) {
	logData := map[string]any{
		"project":       project,
		"chain_key":     req.ChainKey,
		"env":           envName,
		"trace_id":      traceId,
		"cost_duration": cost,
		"no_wait":       true,
		"request":       req,
		"response":      result,
	}
	logComm := logs.LogCommData{Path: path, Method: method}
	if err != nil {
		engine.MysqlLogger.Error(&logs.LogData{LogCommData: logComm, Message: []any{err.Error()}}, logData)
		return
	}
	engine.MysqlLogger.Info(&logs.LogData{LogCommData: logComm}, logData)
}

func (ws *WebServer) handleInvokeWorkflow(w http.ResponseWriter, r *http.Request) {
	var resp = &httputil.CommResponse{}
	project := r.PathValue("project")
	envName := r.PathValue("env")

	signReq := new(signRequest)

	if err := param.NewParam().Parse(r, signReq); err != nil {
		resp.Code = http.StatusBadRequest
		resp.Message = "invalid json: " + err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}

	var req workflow.InvokeRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		resp.Code = http.StatusBadRequest
		resp.Message = "invalid json: " + err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if project == "" {
		resp.Code = http.StatusBadRequest
		resp.Message = "project is required"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if req.ChainKey == "" {
		resp.Code = http.StatusBadRequest
		resp.Message = "chain_key is required"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if req.Payload == nil {
		req.Payload = map[string]any{}
	}

	if signReq.Sign == "" {
		resp.Code = http.StatusBadRequest
		resp.Message = "sign is required"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if err := ws.svc.AuthProjectSecret(r.Context(), project, signReq.Sign, signReq.Timestamp); err != nil {
		writeJSON(w, http.StatusOK, &httputil.CommResponse{
			Code:    http.StatusUnauthorized,
			Message: err.Error(),
		})
		return
	}

	traceId := id.GetUUID(req.Metadata.TraceID)

	startTime := time.Now().UnixMilli()

	var result any
	var err error
	if req.Metadata.NoWait {
		// 检查通过即返回 trace_id，流程在后台执行，结束后由 logInvokeDone 记录结果
		path, method := r.URL.Path, r.Method
		err = ws.svc.InvokeRootChainNoWait(r.Context(), project, req.ChainKey, envName, traceId, req.Payload, func(flowResult any, flowErr error) {
			logInvokeDone(path, method, project, envName, traceId, req, time.Now().UnixMilli()-startTime, flowResult, flowErr)
		})
		if err == nil {
			result = map[string]any{"trace_id": traceId}
		}
	} else {
		result, err = ws.svc.InvokeRootChain(r.Context(), project, req.ChainKey, envName, traceId, req.Payload, req.Metadata.IsAsync)
	}

	cost := time.Now().UnixMilli() - startTime

	resp.Now = conv.String(time.Now())
	resp.Env = envName
	resp.Time = cost
	resp.LogId = ""
	resp.TraceId = traceId
	resp.Params = req
	resp.Debug = nil
	resp.Data = result

	logData := map[string]any{
		"project":       project,
		"chain_key":     req.ChainKey,
		"env":           envName,
		"trace_id":      traceId,
		"cost_duration": cost,
		"request":       req,
		"response":      result,
	}

	logComm := logs.LogCommData{
		Path:   r.URL.Path,
		Method: r.Method,
	}

	if err != nil {
		resp.Code = http.StatusInternalServerError
		resp.Message = err.Error()
		resp.InternalMsg = err.Error()
		logData["code"] = resp.Code

		engine.MysqlLogger.Error(&logs.LogData{
			LogCommData: logComm,
			Message:     []any{err.Error()},
		}, logData)

		writeJSON(w, http.StatusOK, resp)
		return
	}

	resp.Code = 0
	resp.Message = "success"
	logData["code"] = resp.Code

	engine.MysqlLogger.Info(&logs.LogData{
		LogCommData: logComm,
	}, logData)

	writeJSON(w, http.StatusOK, resp)
}

// ============================================================
// EnvConfig API（项目级环境配置：环境变量 / Redis / MySQL）
// ============================================================

type envConfigRequest struct {
	Project     string                `json:"project"`
	EnvName     string                `json:"env_name"`
	Description string                `json:"description,omitempty"`
	EnvVars     []workflow.EnvVar     `json:"env_vars,omitempty"`
	RedisConfig *workflow.RedisConfig `json:"redis_config,omitempty"`
	MySQLConfig *workflow.MySQLConfig `json:"mysql_config,omitempty"`
	// AlertConfig 该环境的告警配置（JSON 对象，页面「告警设置」里维护）。
	// nil 或 enabled=false 表示不告警，测试环境应保持关闭。
	AlertConfig *workflow.EnvAlertConfig `json:"alert_config,omitempty"`
}

func (r *envConfigRequest) toDef(project string) *workflow.EnvConfigDef {
	return &workflow.EnvConfigDef{
		Project:     project,
		EnvName:     r.EnvName,
		Description: r.Description,
		EnvVars:     r.EnvVars,
		RedisConfig: r.RedisConfig,
		MySQLConfig: r.MySQLConfig,
		AlertConfig: r.AlertConfig,
	}
}

func (ws *WebServer) handleListEnvConfigs(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	cfgs, err := ws.svc.ListEnvConfigs(r.Context(), project)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]*workflow.EnvConfigDef, 0, len(cfgs))
	for _, c := range cfgs {
		out = append(out, c.MaskSecrets())
	}
	writeJSON(w, http.StatusOK, out)
}

func (ws *WebServer) handleGetEnvConfig(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	envName := r.PathValue("env_name")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	c, err := ws.svc.GetEnvConfig(r.Context(), project, envName)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, c.MaskSecrets())
}

func (ws *WebServer) handleSaveEnvConfig(w http.ResponseWriter, r *http.Request) {
	var req envConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	req.Project = project
	if req.Project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if req.EnvName == "" {
		writeError(w, http.StatusBadRequest, "env_name is required")
		return
	}
	newDef := req.toDef(req.Project)
	// 列表/详情接口返回的密码是脱敏值，前端原样回传时沿用库里的真实密码
	existing, err := ws.svc.GetEnvConfig(r.Context(), req.Project, req.EnvName)
	if err != nil && !errors.Is(err, workflow.ErrProjectNotFound) {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	newDef.RestoreMaskedSecrets(existing)
	def, err := ws.svc.SaveEnvConfig(r.Context(), newDef)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 立即同步日志收集任务（Redis 地址、日志收集开关的变更马上生效）
	ws.reconcileCollector()
	// Redis 配置变更后执行用的 worker 缓存键随之变化，异步预热新配置
	ws.warmupEnvMQWorker(def.Project, def.EnvName)
	log.Info().Str("project", def.Project).Str("env_name", def.EnvName).Msg("env config saved via web")
	writeJSON(w, http.StatusOK, def.MaskSecrets())
}

// redisTestTimeout 一次 Redis 连通性探测的整体超时（含拨号、鉴权、PING、INFO）。
const redisTestTimeout = 8 * time.Second

// handleTestEnvRedis 根据请求体中的 Redis 配置试连（PING），返回连通结论与简要服务端信息。
// 目的：环境配置页填完 Redis 后先验证是否连得上，避免保存后才发现不可用。该接口不写入任何数据。
func (ws *WebServer) handleTestEnvRedis(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Project     string                `json:"project"`
		EnvName     string                `json:"env_name"`
		RedisConfig *workflow.RedisConfig `json:"redis_config"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	// 该接口会按请求里的地址主动发起连接，只允许项目的 editor/admin 调用（POST 按写操作校验），
	// 避免被普通登录用户拿来探测内网端口
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return
	}
	if project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	req.Project = project
	if req.RedisConfig == nil || req.RedisConfig.Addr == "" {
		writeError(w, http.StatusBadRequest, "redis_config.addr is required")
		return
	}
	// 表单里的密码是脱敏值时，用已保存的环境配置里的真实密码去测
	if req.RedisConfig.Password == workflow.MaskedSecret && req.EnvName != "" {
		existing, err := ws.svc.GetEnvConfig(r.Context(), project, req.EnvName)
		if err != nil && !errors.Is(err, workflow.ErrProjectNotFound) {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		probe := &workflow.EnvConfigDef{RedisConfig: req.RedisConfig}
		probe.RestoreMaskedSecrets(existing)
	}
	ctx, cancel := context.WithTimeout(r.Context(), redisTestTimeout)
	defer cancel()
	out, err := workflow.TestRedisConnect(ctx, req.RedisConfig)
	if err != nil {
		// 连通失败按 200 返回，前端据此展示错误原因（这类失败是用户输入的预期结果，不是服务端异常）
		log.Warn().Str("project", req.Project).Str("env", req.EnvName).
			Str("addr", req.RedisConfig.Addr).Int("db", req.RedisConfig.DB).
			Err(err).Msg("redis connection test failed")
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "error": err.Error(), "addr": req.RedisConfig.Addr, "db": req.RedisConfig.DB,
		})
		return
	}
	out["addr"] = req.RedisConfig.Addr
	out["db"] = req.RedisConfig.DB
	log.Info().Str("project", req.Project).Str("env", req.EnvName).
		Str("addr", req.RedisConfig.Addr).Msg("redis connection test ok")
	writeJSON(w, http.StatusOK, out)
}

// handleOfflineAlertStatus 返回 Activity 离线告警的诊断快照，用于排查「配置了却不告警」。
// 仅管理员可访问（告警配置含环境信息）。
func (ws *WebServer) handleOfflineAlertStatus(w http.ResponseWriter, r *http.Request) {
	if !ws.currentUserIsAdmin(r) {
		writeError(w, http.StatusForbidden, "admin only")
		return
	}
	if ws.collector == nil {
		writeError(w, http.StatusNotFound, "collector not started")
		return
	}
	writeJSON(w, http.StatusOK, ws.collector.OfflineAlertStatus())
}

func (ws *WebServer) handleDeleteEnvConfig(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	envName := r.PathValue("env_name")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if err := ws.svc.DeleteEnvConfig(r.Context(), project, envName); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ws.reconcileCollector()
	log.Info().Str("project", project).Str("env_name", envName).Msg("env config deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

// ============================================================
// 单节点测试（MQ 分布式执行）
// ============================================================

func (ws *WebServer) handleTestNode(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	nodeID := r.PathValue("node_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var req service.TestNodeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	req.Project = project
	req.NodeID = nodeID
	if req.InputParams == nil {
		req.InputParams = map[string]any{}
	}
	if r.URL.Query().Get("save_record") == "false" {
		req.SaveRecord = false
	} else {
		req.SaveRecord = true
	}
	result, err := ws.svc.TestNode(r.Context(), &req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (ws *WebServer) handleListNodeTestRecords(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	nodeID := r.PathValue("node_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	records, err := ws.svc.ListNodeTestRecords(r.Context(), project, nodeID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if records == nil {
		records = []*workflow.NodeTestRecordDef{}
	}
	writeJSON(w, http.StatusOK, records)
}

func (ws *WebServer) handleDeleteNodeTestRecord(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	recordID := r.PathValue("record_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if err := ws.svc.DeleteNodeTestRecord(r.Context(), project, recordID); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

func (ws *WebServer) handleClearNodeTestRecords(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	nodeID := r.PathValue("node_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	deleted, err := ws.svc.ClearNodeTestRecords(r.Context(), project, nodeID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "cleared", "deleted": deleted})
}

// ============================================================
// 辅助函数
// ============================================================

// ============================================================
// Activity API
// ============================================================

func (ws *WebServer) handleListActivities(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	env := r.URL.Query().Get("env")
	isAdmin := ws.currentUserIsAdmin(r)
	activities, err := ws.svc.ListActivities(r.Context(), project, r.URL.Query().Get("tag"), env, isAdmin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if activities == nil {
		activities = []*workflow.ActivityDef{}
	}
	// 注入心跳存活比例（由收集器实时计算，按所选环境隔离），供前端进度条展示。
	// 未选择具体环境时不注入：跨环境聚合会产生误导性结果，前端也不展示。
	if ws.collector != nil && env != "" {
		for _, a := range activities {
			ratio, count := ws.collector.HeartbeatRatio(project, env, a.ActNamespace, a.ActName)
			a.Heartbeat = &workflow.ActivityHeartbeatInfo{Ratio: ratio, Count: count}
		}
	}

	// 列表瘦身：http_config / responses 仅编辑弹窗需要（编辑已改为按 ID 单条获取全量），
	// 列表表格与编排参数编辑器都不依赖这两个字段，这里直接置空降低网络传输体积。
	// 注意：arguments 列表本身用于参数计数与悬浮窗、return_values / arg_template 被编排
	// 参数编辑器（_activityCache）依赖，故不可在此置空，否则会破坏列表展示或编排下拉。
	for _, a := range activities {
		a.HTTPConfig = ""
		a.Responses = nil
	}

	writeJSON(w, http.StatusOK, activities)
}

// logQueryTimeout 日志列表和统计查询的最长时间：日志表很大，不限时会一直占着数据库连接和浏览器请求。
const logQueryTimeout = 30 * time.Second

// limitLogQuery 给日志、统计接口加 logQueryTimeout 时限。
func limitLogQuery(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), logQueryTimeout)
		defer cancel()
		next(w, r.WithContext(ctx))
	}
}

// writeLogQueryError 日志、统计查询失败时返回错误，超时的提示缩小范围。
func writeLogQueryError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(r.Context().Err(), context.DeadlineExceeded) {
		writeError(w, http.StatusGatewayTimeout, fmt.Sprintf("查询超过 %d 秒已停止，请缩小时间范围或增加筛选条件后重试", int(logQueryTimeout.Seconds())))
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

// handleListActivityLogs 查询指定 activity 的执行日志，支持按字段过滤与关键词搜索。
func (ws *WebServer) handleListActivityLogs(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	activityID := r.PathValue("activity_id")
	if activityID == "" {
		writeError(w, http.StatusBadRequest, "activity_id is required")
		return
	}
	q := r.URL.Query()
	filter := &workflow.ActivityLogFilter{
		Level:        q.Get("level"),
		ActNamespace: q.Get("act_namespace"),
		ActName:      q.Get("act_name"),
		EventID:      q.Get("event_id"),
		Env:          q.Get("env"),
		Keyword:      q.Get("keyword"),
		RootChainID:  q.Get("root_chain_id"),
		TraceID:      q.Get("trace_id"),
		SpanID:       q.Get("span_id"),
	}
	if v := q.Get("start"); v != "" {
		if n, e := strconv.ParseInt(v, 10, 64); e == nil {
			filter.Start = n
		}
	}
	if v := q.Get("end"); v != "" {
		if n, e := strconv.ParseInt(v, 10, 64); e == nil {
			filter.End = n
		}
	}
	// 分页：page 从 1 开始，page_size 默认 50，最大 1000
	page := 1
	pageSize := 50
	if v := q.Get("page"); v != "" {
		if n, e := strconv.Atoi(v); e == nil && n > 0 {
			page = n
		}
	}
	if v := q.Get("page_size"); v != "" {
		if n, e := strconv.Atoi(v); e == nil && n > 0 {
			pageSize = n
		}
	}
	filter.Limit = pageSize
	filter.Offset = (page - 1) * pageSize
	// activity_id 是模板 ID，日志按 act_name 关联；解析出 act_name 作为当前 activity 限定条件。
	actName := activityID
	if filter.ActName != "" {
		actName = filter.ActName
	} else if act, gerr := ws.svc.GetActivity(r.Context(), project, activityID); gerr == nil {
		actName = act.ActName
	}
	logs, total, err := ws.svc.ListActivityLogs(r.Context(), project, actName, filter)
	if err != nil {
		writeLogQueryError(w, r, err)
		return
	}
	if logs == nil {
		logs = []*workflow.ActivityLogDef{}
	}
	writeJSON(w, http.StatusOK, workflow.ActivityLogPage{
		List:     logs,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	})
}

// handleListActivityLogsGlobal 跨 Activity 查询执行日志（不限定单个 activity），
// 常用于按 trace_id 查看某次执行链路涉及的所有 activity 记录。
func (ws *WebServer) handleListActivityLogsGlobal(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	q := r.URL.Query()
	traceID := strings.TrimSpace(q.Get("trace_id"))
	if traceID == "" {
		writeError(w, http.StatusBadRequest, "trace_id query parameter is required")
		return
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(q.Get("page_size"))
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 200 {
		pageSize = 200
	}
	filter := &workflow.ActivityLogFilter{
		Level:       q.Get("level"),
		ActName:     q.Get("act_name"),
		EventID:     q.Get("event_id"),
		Env:         q.Get("env"),
		Keyword:     q.Get("keyword"),
		RootChainID: q.Get("root_chain_id"),
		TraceID:     traceID,
		SpanID:      q.Get("span_id"),
		NodeSpanID:  q.Get("node_span_id"),
	}
	if v := q.Get("start"); v != "" {
		if n, e := strconv.ParseInt(v, 10, 64); e == nil {
			filter.Start = n
		}
	}
	if v := q.Get("end"); v != "" {
		if n, e := strconv.ParseInt(v, 10, 64); e == nil {
			filter.End = n
		}
	}
	filter.Limit = pageSize
	filter.Offset = (page - 1) * pageSize
	// actName 留空 → 查询该 project 下所有 activity 的日志（跨 activity）
	logs, total, err := ws.svc.ListActivityLogs(r.Context(), project, "", filter)
	if err != nil {
		writeLogQueryError(w, r, err)
		return
	}
	if logs == nil {
		logs = []*workflow.ActivityLogDef{}
	}
	writeJSON(w, http.StatusOK, workflow.ActivityLogPage{
		List:     logs,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	})
}

func (ws *WebServer) handleCreateActivity(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var def workflow.ActivityDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	def.Project = project
	if def.Status == 0 {
		def.Status = 1
	}
	if err := ws.svc.CreateActivity(r.Context(), &def); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("activity_id", def.ActivityID).Msg("activity created via web")
	writeJSON(w, http.StatusCreated, def)
}

func (ws *WebServer) handleGetActivity(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	activityID := r.PathValue("activity_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	def, err := ws.svc.GetActivity(r.Context(), project, activityID)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, def)
}

func (ws *WebServer) handleUpdateActivity(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	activityID := r.PathValue("activity_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var def workflow.ActivityDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	def.Project = project
	def.ActivityID = activityID
	isAdmin := ws.currentUserIsAdmin(r)
	if err := ws.svc.UpdateActivity(r.Context(), &def, isAdmin); err != nil {
		if errors.Is(err, workflow.ErrActivityPublishedInRootChain) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("activity_id", activityID).Msg("activity updated via web")
	writeJSON(w, http.StatusOK, def)
}

func (ws *WebServer) handleDeleteActivity(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	activityID := r.PathValue("activity_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	isAdmin := ws.currentUserIsAdmin(r)
	if err := ws.svc.DeleteActivity(r.Context(), project, activityID, isAdmin); err != nil {
		if errors.Is(err, workflow.ErrActivityPublishedInRootChain) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Info().Str("project", project).Str("activity_id", activityID).Msg("activity deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

// ============================================================
// Activity 测试（MQ 分布式执行）
// ============================================================

func (ws *WebServer) handleTestActivity(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	activityID := r.PathValue("activity_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	var req service.TestActivityRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	req.Project = project
	req.ActivityID = activityID
	if req.InputParams == nil {
		req.InputParams = map[string]any{}
	}
	if r.URL.Query().Get("save_record") == "false" {
		req.SaveRecord = false
	} else {
		req.SaveRecord = true
	}
	result, err := ws.svc.TestActivity(r.Context(), &req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (ws *WebServer) handleListActivityTestRecords(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	activityID := r.PathValue("activity_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	records, err := ws.svc.ListActivityTestRecords(r.Context(), project, activityID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if records == nil {
		records = []*workflow.ActivityTestRecordDef{}
	}
	writeJSON(w, http.StatusOK, records)
}

func (ws *WebServer) handleDeleteActivityTestRecord(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	recordID := r.PathValue("record_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if err := ws.svc.DeleteActivityTestRecord(r.Context(), project, recordID); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}

// handleListNodeLogs 查询指定 node 的运行日志（收集器落库 wf_node_logs），按时间倒序分页返回。
func (ws *WebServer) handleListNodeLogs(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	nodeID := r.PathValue("node_id")
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	if nodeID == "" {
		writeError(w, http.StatusBadRequest, "node_id path parameter is required")
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	// 支持传入 trace_id 进行查询（按 node_id + trace_id 精确关联该 node 在某链路下的运行日志）
	filter := &workflow.NodeLogFilter{
		NodeID:  nodeID,
		TraceID: strings.TrimSpace(r.URL.Query().Get("trace_id")),
		Limit:   pageSize,
		Offset:  (page - 1) * pageSize,
	}
	filter.Start, _ = strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
	logs, total, err := ws.svc.ListNodeLogsGlobal(r.Context(), project, filter)
	if err != nil {
		writeLogQueryError(w, r, err)
		return
	}
	if logs == nil {
		logs = []*workflow.NodeLogDef{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"list":      logs,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

// handleListNodeLogsGlobal 按条件全局查询 node 运行日志（支持 trace_id 回查），分页返回。
func (ws *WebServer) handleListNodeLogsGlobal(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(q.Get("page_size"))
	if pageSize < 1 {
		pageSize = 50
	}
	if pageSize > 200 {
		pageSize = 200
	}
	filter := &workflow.NodeLogFilter{
		Level:       q.Get("level"),
		NodeID:      q.Get("node_id"),
		NodeName:    q.Get("node_name"),
		Env:         q.Get("env"),
		TraceID:     strings.TrimSpace(q.Get("trace_id")),
		RootChainID: strings.TrimSpace(q.Get("root_chain_id")),
		ChainID:     strings.TrimSpace(q.Get("chain_id")),
		Keyword:     q.Get("keyword"),
		Limit:       pageSize,
		Offset:      (page - 1) * pageSize,
	}
	filter.Start, _ = strconv.ParseInt(q.Get("start"), 10, 64)
	logs, total, err := ws.svc.ListNodeLogsGlobal(r.Context(), project, filter)
	if err != nil {
		writeLogQueryError(w, r, err)
		return
	}
	if logs == nil {
		logs = []*workflow.NodeLogDef{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"list":      logs,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

// handleNodeLogStats 按 node + 天聚合统计每个 node 每天的访问量与错误量。
// 查询参数：project(必填)、env(可选)、node_id(可选，空表示全部 node)、days(可选，默认 7，范围 1~365)。
func (ws *WebServer) handleNodeLogStats(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	q := r.URL.Query()
	env := q.Get("env")
	nodeID := q.Get("node_id")
	days, _ := strconv.Atoi(q.Get("days"))
	if days <= 0 {
		days = 7
	}
	if days > 365 {
		days = 365
	}
	stats, err := ws.svc.NodeLogStats(r.Context(), project, env, nodeID, days)
	if err != nil {
		writeLogQueryError(w, r, err)
		return
	}
	if stats == nil {
		stats = []workflow.NodeLogDayStat{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"list": stats,
	})
}

// handleStatsOverview 统计页概览：汇总卡片、根链执行统计（按发布版本拆分）、错误排行。
// 查询参数：project(必填)、env(可选，选了才统计 activity 在线数)、days(可选，默认 7，范围 1~90)、
// refresh(可选，=1 时跳过 1 分钟缓存重新统计)。
func (ws *WebServer) handleStatsOverview(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
		return
	}
	q := r.URL.Query()
	env := q.Get("env")
	days, _ := strconv.Atoi(q.Get("days"))
	refresh := q.Get("refresh") == "1"
	// 心跳按环境隔离，未选环境时不统计在线数（跨环境聚合会误导）
	var online service.ActivityOnlineFunc
	if ws.collector != nil && env != "" {
		online = func(actNamespace, actName string) bool {
			ratio, _ := ws.collector.HeartbeatRatio(project, env, actNamespace, actName)
			return ratio > 0
		}
	}
	ov, err := ws.svc.StatsOverview(r.Context(), project, env, days, refresh, online)
	if err != nil {
		writeLogQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

// ============================================================
// 公共响应工具
// ============================================================

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// 先编码到缓冲区：避免 Encode 中途失败导致响应体残缺（空 body → 客户端解析 "Unexpected end of JSON input"）
	buf, err := json.Marshal(data)
	if err != nil {
		log.Error().Err(err).Msg("failed to marshal json response")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal error: failed to marshal response"}`))
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// ListenAndServe 启动 HTTP 服务（便捷方法）。
func (ws *WebServer) ListenAndServe(addr string) error {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		addr = config.DefaultListenAddr
	}
	// 接收请求前先把各根链的生效版本加载好，避免重启后第一次调用现场加载；加载失败不影响启动
	ws.svc.PreloadEffectiveChains(context.Background())
	log.Info().Str("addr", addr).Msg("workflow web server starting")
	srv := &http.Server{
		Addr: addr,
		// 必须用 Handler()（套了鉴权中间件），直接用 ws.mux 会让全部 /api 接口免登录
		Handler:           ws.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ws.httpSrvMu.Lock()
	ws.httpSrv = srv
	ws.httpSrvMu.Unlock()
	// Shutdown 主动关闭时返回 ErrServerClosed，属于正常退出
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
