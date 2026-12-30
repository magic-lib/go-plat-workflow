package repo

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-utils/utils"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// RootChainRepo 根规则链仓储，实现 workflow.RootChainStore 接口。
type RootChainRepo struct {
	db *gorm.DB
}

// NewRootChainRepo 创建根链仓储实例。
func NewRootChainRepo(db *gorm.DB) *RootChainRepo {
	return &RootChainRepo{db: db}
}

// Create 创建根链。
// 创建成功后读取数据库自增 ID，生成 R000001 格式的 ChainID 回写；
// 若入参 ChainID 为空则填充该 ChainID；若 ChainKey 为空则默认等于 ChainID。
func (r *RootChainRepo) Create(ctx context.Context, def *workflow.RootChainDef) error {
	var m models.RootChainModel
	m.FromDef(def)

	// 插入前若 ChainID 为空，先用预估的自增 ID 生成占位，满足唯一索引/非空约束
	m.ChainID = utils.RandomString(5)

	if err := r.db.WithContext(ctx).Create(&m).Error; err != nil {
		return err
	}

	// 插入后取真实自增 ID，生成最终 ChainID（格式 R000012）
	finalID := "R" + utils.PadLeft(fmt.Sprintf("%d", m.ID), 6, '0')

	updates := map[string]interface{}{}
	updates["chain_id"] = finalID
	m.ChainID = finalID
	def.ChainID = finalID

	// ChainKey 为空则默认等于 ChainID
	if def.ChainKey == "" {
		chainKey := fmt.Sprintf("%s-%s", finalID, utils.RandomString(5))
		m.ChainKey = chainKey
		def.ChainKey = chainKey
		updates["chain_key"] = chainKey
	} else if def.ChainKey != m.ChainKey {
		// 调用方指定了 ChainKey，同步回填到 def
		def.ChainKey = m.ChainKey
	}

	if len(updates) > 0 {
		if err := r.db.WithContext(ctx).
			Model(&models.RootChainModel{}).
			Where("id = ?", m.ID).
			Updates(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

// GetByKey 按项目+ChainKey 查询根链（project 与 chain_key 联合唯一，用于以业务键直接调用主链）。
func (r *RootChainRepo) GetByKey(ctx context.Context, project, chainKey string) (*workflow.RootChainDef, error) {
	var m models.RootChainModel
	err := r.db.WithContext(ctx).
		Where("project = ? AND chain_key = ? AND status = ?", project, chainKey, models.NodeStatusEnabled).
		Take(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, workflow.ErrRootChainNotFound
		}
		return nil, err
	}
	return m.ToDef(), nil
}

// ListReleasedKeys 列出全部项目里已启用、且发布过的根链，只返回 project、chain_id、chain_key。
func (r *RootChainRepo) ListReleasedKeys(ctx context.Context) ([]*workflow.RootChainDef, error) {
	var rows []models.RootChainModel
	err := r.db.WithContext(ctx).
		Select("project", "chain_id", "chain_key").
		Where("status = ?", models.NodeStatusEnabled).
		Where("EXISTS (?)", r.db.Model(&models.RootChainReleaseModel{}).
			Select("1").
			Where("wf_root_chain_releases.project = wf_root_chains.project AND wf_root_chain_releases.chain_id = wf_root_chains.chain_id")).
		Order("project, chain_id").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	defs := make([]*workflow.RootChainDef, 0, len(rows))
	for _, m := range rows {
		defs = append(defs, &workflow.RootChainDef{Project: m.Project, ChainID: m.ChainID, ChainKey: m.ChainKey})
	}
	return defs, nil
}

// GetByID 按根链 ID 查询（不限项目，供 engine 等只有 chainID 的场景使用）。
// chain_id 单独不是唯一键，多个项目同名时取 id 最小的一条；只在子查询里按 id 排序，
// 避免带 dsl_json 等大字段的整行参与排序而超出 sort_buffer_size（Error 1038）。
func (r *RootChainRepo) GetByID(ctx context.Context, chainID string) (*workflow.RootChainDef, error) {
	var m models.RootChainModel
	firstID := r.db.WithContext(ctx).
		Model(&models.RootChainModel{}).
		Select("id").
		Where("chain_id = ? AND status = ?", chainID, models.NodeStatusEnabled).
		Order("id").
		Limit(1)
	err := r.db.WithContext(ctx).Where("id = (?)", firstID).Take(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, workflow.ErrRootChainNotFound
		}
		return nil, err
	}
	return m.ToDef(), nil
}

// GetByProjectID 按项目 + 根链 ID 查询；chain_id 属于其它项目时按不存在处理，避免跨项目读取或发布。
func (r *RootChainRepo) GetByProjectID(ctx context.Context, project, chainID string) (*workflow.RootChainDef, error) {
	var m models.RootChainModel
	err := r.db.WithContext(ctx).
		Where("project = ? AND chain_id = ? AND status = ?", project, chainID, models.NodeStatusEnabled).
		Take(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, workflow.ErrRootChainNotFound
		}
		return nil, err
	}
	return m.ToDef(), nil
}

// List 列出指定项目下所有启用的根链。
func (r *RootChainRepo) List(ctx context.Context, project string) ([]*workflow.RootChainDef, error) {
	var modelsList []models.RootChainModel
	err := r.db.WithContext(ctx).
		Where("project = ? AND status = ?", project, models.NodeStatusEnabled).
		Find(&modelsList).Error
	if err != nil {
		return nil, err
	}
	defs := make([]*workflow.RootChainDef, 0, len(modelsList))
	for i := range modelsList {
		defs = append(defs, modelsList[i].ToDef())
	}
	return defs, nil
}

// Update 更新根链，每次更新 edit_version 加 1，成功后把新版本号回填到 def.EditVersion。
// def.BaseEditVersion 非 nil 时按乐观锁更新（条件只比较整数 edit_version）：版本已变化返回 ErrRootChainEditConflict。
func (r *RootChainRepo) Update(ctx context.Context, def *workflow.RootChainDef) error {
	query := r.db.WithContext(ctx).
		Model(&models.RootChainModel{}).
		Where("project = ? AND chain_id = ?", def.Project, def.ChainID)
	if def.BaseEditVersion != nil {
		query = query.Where("edit_version = ?", *def.BaseEditVersion)
	}
	result := query.
		Updates(map[string]interface{}{
			"edit_version":            gorm.Expr("edit_version + 1"),
			"name":                    def.Name,
			"description":             def.Description,
			"dsl_json":                def.DSLJSON,
			"status":                  def.Status,
			"node_ids":                def.NodeIDs,
			"sub_chain_ids":           def.SubChainIDs,
			"connections_data":        def.ConnectionsData,
			"node_param_overrides":    def.NodeParamOverrides,
			"node_switch_overrides":   def.NodeSwitchOverrides,
			"node_name_overrides":     def.NodeNameOverrides,
			"node_collapse_overrides": def.NodeCollapseOverrides,
			"node_mock_overrides":     def.NodeMockOverrides,
			"root_responses":          def.RootResponses,
		})
	if result.Error != nil {
		return result.Error
	}
	var cur models.RootChainModel
	err := r.db.WithContext(ctx).
		Select("edit_version", "updated_at").
		Where("project = ? AND chain_id = ?", def.Project, def.ChainID).
		First(&cur).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return workflow.ErrRootChainNotFound
		}
		return fmt.Errorf("query root chain edit version: %w", err)
	}
	if result.RowsAffected == 0 {
		if def.BaseEditVersion == nil {
			return workflow.ErrRootChainNotFound
		}
		return fmt.Errorf("%w: 该根链已被其他页面保存过（打开时版本 %d，当前版本 %d，更新于 %s）",
			workflow.ErrRootChainEditConflict, *def.BaseEditVersion, cur.EditVersion, cur.UpdatedAt.Format("2006-01-02 15:04:05"))
	}
	def.EditVersion = cur.EditVersion
	if def.BaseEditVersion != nil {
		// 乐观锁命中时本次更新的结果就是 base+1；查询前若又被别人保存，不能把对方的版本号当成自己的
		def.EditVersion = *def.BaseEditVersion + 1
	}
	return nil
}

// Delete 物理删除根链（按 project + chainID）。
// 注意：必须使用 Unscoped 物理删除而非软删除——唯一索引 uk_project_chain_id 不包含
// deleted_at，软删除的旧行仍占用唯一键，会导致同 ID 更新/重建时报 duplicate entry。
// 该根链已逻辑删除的发布记录在同一事务里一起物理删除；未删除的不动，有未删除的发布记录时由 service 拒绝删除根链。
func (r *RootChainRepo) Delete(ctx context.Context, project, chainID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.
			Where("project = ? AND chain_id = ?", project, chainID).
			Unscoped().
			Delete(&models.RootChainModel{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return workflow.ErrRootChainNotFound
		}
		if err := tx.Unscoped().
			Where("project = ? AND chain_id = ? AND deleted_at IS NOT NULL", project, chainID).
			Delete(&models.RootChainReleaseModel{}).Error; err != nil {
			return fmt.Errorf("delete releases of root chain %s: %w", chainID, err)
		}
		return nil
	})
}
