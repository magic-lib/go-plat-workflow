package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/rulego/rulego/api/types"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
)

// 流程执行路径查看页按「当时执行的版本」画图：节点日志里记了发布版本（root_chain_release_id，形如 R000005@3）时，
// 用该版本的发布快照；没有记录的是草稿执行，草稿没有快照，只能用当前编排。

// flowReleaseVersion 解析发布版本标识 R000005@3，返回根链 ID 与版本号；空串或格式不对时 ok=false。
func flowReleaseVersion(releaseID string) (chainID string, version int, ok bool) {
	chainID, v, found := strings.Cut(strings.TrimSpace(releaseID), "@")
	if !found || chainID == "" {
		return "", 0, false
	}
	version, err := strconv.Atoi(v)
	if err != nil || version <= 0 {
		return "", 0, false
	}
	return chainID, version, true
}

// flowTraceRelease 查这次执行用的发布版本标识；草稿执行返回空串，found=false 表示没有查到日志。
func (ws *WebServer) flowTraceRelease(ctx context.Context, project, rootChainID, subChainID, traceID string) (releaseID string, found bool, err error) {
	if traceID == "" {
		return "", false, nil
	}
	list, _, err := ws.svc.ListNodeLogsGlobal(ctx, project, &workflow.NodeLogFilter{
		TraceID: traceID, RootChainID: rootChainID, ChainID: subChainID, Limit: 1,
	})
	if err != nil {
		return "", false, fmt.Errorf("query trace release: %w", err)
	}
	if len(list) == 0 || list[0] == nil {
		return "", false, nil
	}
	return list[0].RootChainReleaseID, true, nil
}

// embeddedFlowSubChain 从发布快照的 DSL 里取出嵌入的子链结构；快照没有嵌入该子链（早期发布的版本）时返回 nil。
func embeddedFlowSubChain(dslJSON, subChainID string) (*workflow.SubChainDef, error) {
	embedded, ok := engine.ExtractEmbeddedSubChains([]byte(dslJSON))
	if !ok {
		return nil, nil
	}
	ids := make([]string, 0, 1)
	for id := range embedded {
		if engine.EmbeddedSubChainBaseID(id) == subChainID {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// shortcut: 同一子链在快照里有多份不同内容（多级嵌套保存时间不同）时固定取一份，需要区分时改为按调用路径取
	sort.Strings(ids)
	raw := embedded[ids[0]]
	var rc types.RuleChain
	if err := json.Unmarshal(raw, &rc); err != nil {
		return nil, fmt.Errorf("parse embedded sub chain %s: %w", ids[0], err)
	}
	nodeIDs, subIDs := []string{}, []string{}
	for _, n := range rc.Metadata.Nodes {
		if n == nil {
			continue
		}
		if engine.IsSubChainNode(n) {
			subIDs = append(subIDs, n.Id)
		} else {
			nodeIDs = append(nodeIDs, n.Id)
		}
	}
	conns := make([]workflow.ConnectionDef, 0, len(rc.Metadata.Connections))
	for _, c := range rc.Metadata.Connections {
		conns = append(conns, workflow.ConnectionDef{FromID: c.FromId, ToID: c.ToId, Type: c.Type, Label: c.Label})
	}
	connJSON, err := json.Marshal(conns)
	if err != nil {
		return nil, fmt.Errorf("marshal embedded sub chain %s connections: %w", ids[0], err)
	}
	return &workflow.SubChainDef{
		ChainID:         subChainID,
		Name:            rc.RuleChain.Name,
		NodeIDs:         strings.Join(nodeIDs, ","),
		SubChainIDs:     strings.Join(subIDs, ","),
		ConnectionsData: string(connJSON),
		DSLJSON:         string(raw),
	}, nil
}

func flowViewOfSubChain(sub *workflow.SubChainDef, versionText string) flowShareChain {
	return flowShareChain{
		ChainID:             sub.ChainID,
		Name:                sub.Name,
		NodeIDs:             sub.NodeIDs,
		SubChainIDs:         sub.SubChainIDs,
		ConnectionsData:     sub.ConnectionsData,
		NodeNameOverrides:   sub.NodeNameOverrides,
		NodeSwitchOverrides: sub.NodeSwitchOverrides,
		DSLJSON:             slimFlowDSL(sub.DSLJSON),
		VersionText:         versionText,
	}
}

// loadFlowChain 取画图用的链结构：traceID 是发布版本执行的用该版本快照（已删除的版本也能查），否则用当前编排。
// subChainID 非空时画该子链；mustBelong=true 时子链必须是该根链用到的（分享链接只能看这一条根链）。
// 出错时返回应答的 HTTP 状态码。
func (ws *WebServer) loadFlowChain(ctx context.Context, project, rootChainID, subChainID, traceID string, mustBelong bool) (*flowShareChain, int, error) {
	releaseID, executed, err := ws.flowTraceRelease(ctx, project, rootChainID, subChainID, traceID)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	const current = "显示当前编排"
	versionText := ""
	if executed {
		versionText = "草稿执行，" + current
	}

	var release *workflow.RootChainReleaseDef
	if relChainID, version, ok := flowReleaseVersion(releaseID); ok && (rootChainID == "" || relChainID == rootChainID) {
		release, err = ws.svc.GetRootChainRelease(ctx, project, relChainID, version, true)
		switch {
		case err == nil:
			versionText = fmt.Sprintf("发布版本 v%d", version)
		case errors.Is(err, workflow.ErrReleaseNotFound):
			versionText = fmt.Sprintf("发布版本 v%d 已不存在，%s", version, current)
		default:
			return nil, http.StatusInternalServerError, fmt.Errorf("get release %s: %w", releaseID, err)
		}
	}

	if subChainID != "" && release != nil {
		sub, err := embeddedFlowSubChain(release.DSLJSON, subChainID)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if sub != nil {
			view := flowViewOfSubChain(sub, versionText)
			return &view, http.StatusOK, nil
		}
		// 早期发布的版本没有嵌入子链，执行时就是实时取子链的，没有当时的内容可看
		versionText += "，子链" + current
	}

	var view flowShareChain
	switch {
	case release != nil:
		view = flowShareChain{
			ChainID:             release.ChainID,
			Name:                release.Name,
			NodeIDs:             release.NodeIDs,
			SubChainIDs:         release.SubChainIDs,
			ConnectionsData:     release.ConnectionsData,
			NodeNameOverrides:   release.NodeNameOverrides,
			NodeSwitchOverrides: release.NodeSwitchOverrides,
			DSLJSON:             slimFlowDSL(release.DSLJSON),
			VersionText:         versionText,
		}
	case subChainID == "" || mustBelong:
		chain, err := ws.svc.GetRootChain(ctx, project, rootChainID)
		if err != nil {
			if errors.Is(err, workflow.ErrRootChainNotFound) {
				return nil, http.StatusNotFound, errors.New("root chain not found")
			}
			return nil, http.StatusInternalServerError, err
		}
		view = flowShareChain{
			ChainID:             chain.ChainID,
			Name:                chain.Name,
			NodeIDs:             chain.NodeIDs,
			SubChainIDs:         chain.SubChainIDs,
			ConnectionsData:     chain.ConnectionsData,
			NodeNameOverrides:   chain.NodeNameOverrides,
			NodeSwitchOverrides: chain.NodeSwitchOverrides,
			DSLJSON:             slimFlowDSL(chain.DSLJSON),
			VersionText:         versionText,
		}
	}
	if subChainID == "" {
		return &view, http.StatusOK, nil
	}

	get := func(ctx context.Context, id string) (*workflow.SubChainDef, error) {
		return ws.svc.GetSubChain(ctx, project, id)
	}
	var sub *workflow.SubChainDef
	if mustBelong {
		sub, err = findFlowShareSubChain(ctx, view.SubChainIDs, subChainID, get)
	} else {
		sub, err = get(ctx, subChainID)
	}
	if err != nil {
		if errors.Is(err, workflow.ErrSubChainNotFound) {
			if mustBelong {
				return nil, http.StatusNotFound, fmt.Errorf("子链 %s 不在根链 %s 下", subChainID, rootChainID)
			}
			return nil, http.StatusNotFound, errors.New("sub chain not found")
		}
		return nil, http.StatusInternalServerError, err
	}
	view = flowViewOfSubChain(sub, versionText)
	return &view, http.StatusOK, nil
}

// handleGetFlowChain 登录态下取流程执行路径查看页要画的链结构（分享链接走 /api/flow-view/shared）。
// GET /api/flow-view/chain?project=xx&chain_id=R000012&sub_chain_id=S000003&trace_id=xxx，chain_id 与 sub_chain_id 至少传一个。
func (ws *WebServer) handleGetFlowChain(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	project := projectParam(r)
	chainID := strings.TrimSpace(q.Get("chain_id"))
	subChainID := strings.TrimSpace(q.Get("sub_chain_id"))
	if project == "" || (chainID == "" && subChainID == "") {
		writeError(w, http.StatusBadRequest, "project and chain_id (or sub_chain_id) are required")
		return
	}
	view, status, err := ws.loadFlowChain(r.Context(), project, chainID, subChainID, strings.TrimSpace(q.Get("trace_id")), false)
	if err != nil {
		if status >= http.StatusInternalServerError {
			log.Error().Err(err).Str("project", project).Str("chain_id", chainID).Str("sub_chain_id", subChainID).Msg("load flow-view chain failed")
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, view)
}
