package repo

import (
	"context"
	"encoding/json"
	"fmt"

	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// OptionSetRepo 公共可选值仓储。
type OptionSetRepo struct {
	db *gorm.DB
}

// NewOptionSetRepo 创建公共可选值仓储实例。
func NewOptionSetRepo(db *gorm.DB) *OptionSetRepo {
	return &OptionSetRepo{db: db}
}

// List 列出项目下的公共可选值。
func (r *OptionSetRepo) List(ctx context.Context, project string) ([]*workflow.OptionSetDef, error) {
	var rows []models.OptionSetModel
	if err := r.db.WithContext(ctx).Where("project = ?", project).Order("set_key").Find(&rows).Error; err != nil {
		return nil, err
	}
	defs := make([]*workflow.OptionSetDef, 0, len(rows))
	for i := range rows {
		def, err := rows[i].ToDef()
		if err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	return defs, nil
}

// Create 新增一份公共可选值。
func (r *OptionSetRepo) Create(ctx context.Context, def *workflow.OptionSetDef) error {
	options, err := json.Marshal(def.Options)
	if err != nil {
		return fmt.Errorf("marshal options: %w", err)
	}
	return r.db.WithContext(ctx).Create(&models.OptionSetModel{
		Project: def.Project, SetKey: def.Key, Name: def.Name, Remark: def.Remark, Options: string(options), Version: 1,
	}).Error
}

// Update 按版本号更新名称、备注和可选值；版本已变化返回 ErrOptionSetConflict。
func (r *OptionSetRepo) Update(ctx context.Context, def *workflow.OptionSetDef) error {
	options, err := json.Marshal(def.Options)
	if err != nil {
		return fmt.Errorf("marshal options: %w", err)
	}
	result := r.db.WithContext(ctx).Model(&models.OptionSetModel{}).
		Where("project = ? AND set_key = ? AND version = ?", def.Project, def.Key, def.Version).
		Updates(map[string]any{
			"name": def.Name, "remark": def.Remark, "options": string(options), "version": gorm.Expr("version + 1"),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return workflow.ErrOptionSetConflict
	}
	return nil
}

// Delete 删除一份公共可选值。
func (r *OptionSetRepo) Delete(ctx context.Context, project, key string) error {
	result := r.db.WithContext(ctx).Where("project = ? AND set_key = ?", project, key).Delete(&models.OptionSetModel{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return workflow.ErrOptionSetNotFound
	}
	return nil
}
