package web

import (
	"encoding/json"
	"net/http"

	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
)

// nodeMockPreviewRequest 预览节点 Mock 的请求。
type nodeMockPreviewRequest struct {
	// Config 节点 Mock 配置（与保存到根链草稿的结构一致）
	Config *nodemock.Config `json:"config"`
	// Arguments 预览用的节点入参（模板 .Data.arguments、字段「取入参」从这里取）
	Arguments map[string]any `json:"arguments"`
	// Responses 节点返回值定义，用于比对字段与类型（可选）
	Responses []nodemock.ResponseDef `json:"responses"`
	// Count 生成几个样例，默认 3，最多 nodemock.MaxPreviewSamples
	Count int `json:"count"`
}

// handleNodeMockFuncs 列出节点 Mock 可用的 gofakeit 随机函数（编排页「随机函数」下拉）。
func (ws *WebServer) handleNodeMockFuncs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, nodemock.ListFuncs())
}

// handleNodeMockPreview 按节点 Mock 配置生成几个样例，并与返回值定义比对，不执行流程。
func (ws *WebServer) handleNodeMockPreview(w http.ResponseWriter, r *http.Request) {
	var req nodeMockPreviewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if req.Config == nil {
		writeError(w, http.StatusBadRequest, "config is required")
		return
	}
	count := req.Count
	if count <= 0 {
		count = 3
	}
	samples, err := nodemock.Preview(req.Config, req.Arguments, count)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	warnings := nodemock.CheckResponses(samples[0], req.Responses)
	if warnings == nil {
		warnings = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"samples":  samples,
		"warnings": warnings,
	})
}
