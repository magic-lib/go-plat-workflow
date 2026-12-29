package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

func writeOptionSetError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workflow.ErrOptionSetValueInUse):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "option_value_in_use"})
	case errors.Is(err, workflow.ErrOptionSetReferenced), errors.Is(err, workflow.ErrOptionSetConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, workflow.ErrOptionSetInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, workflow.ErrOptionSetNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func requireProjectParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	project := projectParam(r)
	if project == "" {
		writeError(w, http.StatusBadRequest, "project query parameter is required")
	}
	return project, project != ""
}

// handleListOptionSets 列出项目下的公共可选值。
func (ws *WebServer) handleListOptionSets(w http.ResponseWriter, r *http.Request) {
	project, ok := requireProjectParam(w, r)
	if !ok {
		return
	}
	sets, err := ws.svc.ListOptionSets(r.Context(), project)
	if err != nil {
		writeOptionSetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sets)
}

// handleCreateOptionSet 新增公共可选值。
func (ws *WebServer) handleCreateOptionSet(w http.ResponseWriter, r *http.Request) {
	project, ok := requireProjectParam(w, r)
	if !ok {
		return
	}
	var def workflow.OptionSetDef
	if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	def.Project = project
	if err := ws.svc.CreateOptionSet(r.Context(), &def); err != nil {
		writeOptionSetError(w, err)
		return
	}
	log.Info().Str("project", project).Str("key", def.Key).Msg("option set created via web")
	writeJSON(w, http.StatusCreated, map[string]string{"message": "created"})
}

// handleUpdateOptionSet 修改公共可选值；去掉的值仍在使用时返回 409 + code=option_value_in_use，
// 用户确认后带 confirmed=true 重新提交。
func (ws *WebServer) handleUpdateOptionSet(w http.ResponseWriter, r *http.Request) {
	project, ok := requireProjectParam(w, r)
	if !ok {
		return
	}
	var req struct {
		workflow.OptionSetDef
		Confirmed bool `json:"confirmed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	req.Project, req.Key = project, r.PathValue("key")
	if err := ws.svc.UpdateOptionSet(r.Context(), &req.OptionSetDef, req.Confirmed); err != nil {
		writeOptionSetError(w, err)
		return
	}
	log.Info().Str("project", project).Str("key", req.Key).Msg("option set updated via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "updated"})
}

// handleDeleteOptionSet 删除公共可选值。
func (ws *WebServer) handleDeleteOptionSet(w http.ResponseWriter, r *http.Request) {
	project, ok := requireProjectParam(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if err := ws.svc.DeleteOptionSet(r.Context(), project, key); err != nil {
		writeOptionSetError(w, err)
		return
	}
	log.Info().Str("project", project).Str("key", key).Msg("option set deleted via web")
	writeJSON(w, http.StatusOK, map[string]string{"message": "deleted"})
}
