package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

func writeReleaseEditError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, workflow.ErrReleaseNotFound), errors.Is(err, workflow.ErrRootChainNotFound):
		code = http.StatusNotFound
	case errors.Is(err, workflow.ErrInvalidReleaseVersion), errors.Is(err, workflow.ErrParamValueNotInOptions):
		code = http.StatusBadRequest
	case errors.Is(err, workflow.ErrReleaseLocked):
		code = http.StatusConflict
	}
	msg := err.Error()
	for _, e := range []error{workflow.ErrInvalidReleaseVersion, workflow.ErrReleaseLocked} {
		msg = strings.TrimPrefix(msg, e.Error()+": ")
	}
	writeError(w, code, msg)
}

// handleGetReleaseForEdit GET /api/root-chains/{chain_id}/releases/{version}/edit?project=xxx
// 返回发布版本的快照，供编排页编辑。
func (ws *WebServer) handleGetReleaseForEdit(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	version, err := workflow.ParseReleaseVersion(r.PathValue("version"))
	if project == "" || err != nil {
		writeError(w, http.StatusBadRequest, "project and a valid version are required")
		return
	}
	view, err := ws.svc.GetReleaseForEdit(r.Context(), project, r.PathValue("chain_id"), version)
	if err != nil {
		writeReleaseEditError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// decodeReleaseEdit 解析编排页提交的发布版本修改内容；校验不通过时已写好错误响应，返回 ok=false。
func (ws *WebServer) decodeReleaseEdit(w http.ResponseWriter, r *http.Request) (req *executeRequest, version string, ok bool) {
	req = &executeRequest{}
	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return nil, "", false
	}
	project, ok := ws.resolveProject(w, r, req.Project)
	if !ok {
		return nil, "", false
	}
	version, err := workflow.ParseReleaseVersion(r.PathValue("version"))
	if project == "" || err != nil {
		writeError(w, http.StatusBadRequest, "project and a valid version are required")
		return nil, "", false
	}
	if err := workflow.ValidateChainExecTimeoutSeconds(req.ExecTimeoutSeconds); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return nil, "", false
	}
	req.Project, req.ChainID = project, r.PathValue("chain_id")
	return req, version, true
}

// handleUpdateRelease PUT /api/root-chains/{chain_id}/releases/{version}
// 直接修改发布版本的内容；当前生效和标记稳定的版本返回 409。改的都不是生效版本，不需要清线上缓存。
func (ws *WebServer) handleUpdateRelease(w http.ResponseWriter, r *http.Request) {
	req, version, ok := ws.decodeReleaseEdit(w, r)
	if !ok {
		return
	}
	release, err := ws.svc.UpdateRelease(r.Context(), req.buildRequest(), version, req.BasePublishedAt)
	if err != nil {
		writeReleaseEditError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, release)
}

// handlePublishEditedRelease POST /api/root-chains/{chain_id}/releases/{version}/publish
// 把编排页在 {version} 上的修改发布为它的子版本；save_as_editing=true 时子版本为编辑中。已有生效版本时不切换，不需要清线上缓存；没有生效版本而直接生效时由 service 清。
func (ws *WebServer) handlePublishEditedRelease(w http.ResponseWriter, r *http.Request) {
	req, version, ok := ws.decodeReleaseEdit(w, r)
	if !ok {
		return
	}
	release, err := ws.svc.PublishEditedRelease(r.Context(), req.buildRequest(), version, strings.TrimSpace(req.PublishVersionNo), req.SaveAsEditing, req.BasePublishedAt)
	if err != nil {
		writeReleaseEditError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, release)
}

// handleFinishReleaseEditing POST /api/root-chains/{chain_id}/releases/{version}/finish-editing?project=xxx
// 把编辑中的版本重新发布，版本号不变；已有生效版本时不切换，不需要清线上缓存；没有生效版本而直接生效时由 service 清。
func (ws *WebServer) handleFinishReleaseEditing(w http.ResponseWriter, r *http.Request) {
	project := projectParam(r)
	version, err := workflow.ParseReleaseVersion(r.PathValue("version"))
	if project == "" || err != nil {
		writeError(w, http.StatusBadRequest, "project and a valid version are required")
		return
	}
	release, err := ws.svc.FinishReleaseEditing(r.Context(), project, r.PathValue("chain_id"), version)
	if err != nil {
		writeReleaseEditError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, release)
}
