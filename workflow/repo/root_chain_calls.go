package repo

import (
	"context"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// mayCallRootChainSQL 只保留可能引用根链的 DSL：含调用根链节点、循环体为根链的循环节点，
// 或引用了子链（子链里可能有调用根链节点，且旧数据的子链内容没有嵌入 DSL，需要再按子链 ID 读取）。
// 由数据库过滤，不引用任何根链的 DSL 不必传回来。JSON 列转成文本后冒号后带一个空格。
const mayCallRootChainSQL = `(dsl_json LIKE '%custom/RootChainCall%' OR dsl_json LIKE '%rootchain%'` +
	` OR dsl_json LIKE '%custom/SubChainCall%' OR dsl_json LIKE '%subchain%' OR dsl_json LIKE '%"type": "flow"%')`

// ListCallCandidates 按 ID 查询启用中、且草稿可能引用根链的根链，只取 chain_id、name、dsl_json。
func (r *RootChainRepo) ListCallCandidates(ctx context.Context, project string, chainIDs []string) ([]*workflow.RootChainDef, error) {
	if len(chainIDs) == 0 {
		return nil, nil
	}
	var list []models.RootChainModel
	err := r.db.WithContext(ctx).
		Select("chain_id", "name", "dsl_json").
		Where("project = ? AND chain_id IN ? AND status = ?", project, chainIDs, models.NodeStatusEnabled).
		Where(mayCallRootChainSQL).
		Find(&list).Error
	if err != nil {
		return nil, err
	}
	defs := make([]*workflow.RootChainDef, 0, len(list))
	for i := range list {
		defs = append(defs, list[i].ToDef())
	}
	return defs, nil
}

// ListCurrentCallCandidates 按根链 ID 查询当前线上版本里可能引用根链的，只取 chain_id、name、dsl_json。
func (r *RootChainReleaseRepo) ListCurrentCallCandidates(ctx context.Context, project string, chainIDs []string) ([]*workflow.RootChainReleaseDef, error) {
	if len(chainIDs) == 0 {
		return nil, nil
	}
	var list []models.RootChainReleaseModel
	err := r.db.WithContext(ctx).
		Select("chain_id", "name", "dsl_json").
		Where("project = ? AND chain_id IN ? AND is_current = ? AND chain_id IN (SELECT chain_id FROM wf_root_chains WHERE project = ?)", project, chainIDs, true, project).
		Where(mayCallRootChainSQL).
		Find(&list).Error
	if err != nil {
		return nil, err
	}
	defs := make([]*workflow.RootChainReleaseDef, 0, len(list))
	for i := range list {
		defs = append(defs, list[i].ToDef())
	}
	return defs, nil
}
