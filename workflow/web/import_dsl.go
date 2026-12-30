package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// handleImportDraftDSL POST /api/root-chains/{chain_id}/import-dsl  body: { project, dsl, confirmed }
// 把当前草稿存到发布记录，再用粘贴的 DSL 更新草稿；和本项目定义有差异时返回 409 + code=dsl_need_confirm。
func (ws *WebServer) handleImportDraftDSL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Project   string `json:"project"`
		DSL       string `json:"dsl"`
		Confirmed bool   `json:"confirmed"`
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
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	result, err := ws.svc.ImportDraftDSL(r.Context(), project, r.PathValue("chain_id"), req.DSL, req.Confirmed)
	if err == nil {
		writeJSON(w, http.StatusOK, result)
		return
	}
	status, code := http.StatusInternalServerError, ""
	switch {
	case errors.Is(err, workflow.ErrRootChainNotFound):
		status = http.StatusNotFound
	case errors.Is(err, workflow.ErrInvalidDSL), errors.Is(err, workflow.ErrDSLBuildFailed), errors.Is(err, workflow.ErrParamValueNotInOptions):
		status = http.StatusBadRequest
	case errors.Is(err, workflow.ErrDSLNeedConfirm):
		status, code = http.StatusConflict, "dsl_need_confirm"
	case errors.Is(err, workflow.ErrRootChainEditConflict):
		status, code = http.StatusConflict, "root_chain_edit_conflict"
	case errors.Is(err, workflow.ErrRootChainCycle):
		status, code = http.StatusConflict, "root_chain_cycle"
	}
	msg := err.Error()
	for _, e := range []error{workflow.ErrInvalidDSL, workflow.ErrDSLNeedConfirm} {
		msg = strings.TrimPrefix(msg, e.Error()+": ")
	}
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}
