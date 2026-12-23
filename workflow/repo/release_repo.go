package repo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// RootChainReleaseRepo 根链发布版本仓储，实现 workflow.RootChainReleaseStore 接口。
type RootChainReleaseRepo struct {
	db *gorm.DB
}

// NewRootChainReleaseRepo 创建根链发布版本仓储实例。
func NewRootChainReleaseRepo(db *gorm.DB) *RootChainReleaseRepo {
	return &RootChainReleaseRepo{db: db}
}

// Create 创建发布版本。
func (r *RootChainReleaseRepo) Create(ctx context.Context, def *workflow.RootChainReleaseDef) error {
	var m models.RootChainReleaseModel
	m.FromDef(def)
	return r.db.WithContext(ctx).Create(&m).Error
}

// ListByChain 列出指定根链的所有发布版本（按版本号倒序）。
// 整行带 dsl_json 等大字段，放在数据库里排序可能超出 sort_buffer_size（Error 1038），因此取回后在内存里排序。
func (r *RootChainReleaseRepo) ListByChain(ctx context.Context, project, chainID string) ([]*workflow.RootChainReleaseDef, error) {
	var modelsList []models.RootChainReleaseModel
	err := r.db.WithContext(ctx).
		Where("project = ? AND chain_id = ?", project, chainID).
		Find(&modelsList).Error
	if err != nil {
		return nil, err
	}
	slices.SortFunc(modelsList, func(a, b models.RootChainReleaseModel) int {
		return cmp.Compare(b.Version, a.Version)
	})
	defs := make([]*workflow.RootChainReleaseDef, 0, len(modelsList))
	for i := range modelsList {
		defs = append(defs, modelsList[i].ToDef())
	}
	return defs, nil
}

// GetByVersion 查询指定发布版本。
func (r *RootChainReleaseRepo) GetByVersion(ctx context.Context, project, chainID string, version int) (*workflow.RootChainReleaseDef, error) {
	var m models.RootChainReleaseModel
	err := r.db.WithContext(ctx).
		Where("project = ? AND chain_id = ? AND version = ?", project, chainID, version).
		Take(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, workflow.ErrReleaseNotFound
		}
		return nil, err
	}
	return m.ToDef(), nil
}

// GetByVersionUnscoped 同 GetByVersion，但已删除（软删除）的版本也能查到，供查看历史执行用。
func (r *RootChainReleaseRepo) GetByVersionUnscoped(ctx context.Context, project, chainID string, version int) (*workflow.RootChainReleaseDef, error) {
	return (&RootChainReleaseRepo{db: r.db.Unscoped()}).GetByVersion(ctx, project, chainID, version)
}

// GetCurrent 查询当前生产环境使用的发布版本。
// 整行带 dsl_json 等大字段，参与排序会超出 sort_buffer_size（Error 1038），因此只在子查询里按 id 排序，再按主键取整行；
// 发布过程中可能短暂存在两条生效记录，取 id 最小（切换前）的一条。
func (r *RootChainReleaseRepo) GetCurrent(ctx context.Context, project, chainID string) (*workflow.RootChainReleaseDef, error) {
	var m models.RootChainReleaseModel
	currentID := r.db.WithContext(ctx).
		Model(&models.RootChainReleaseModel{}).
		Select("id").
		Where("project = ? AND chain_id = ? AND is_current = ?", project, chainID, true).
		Order("id").
		Limit(1)
	err := r.db.WithContext(ctx).Where("id = (?)", currentID).Take(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, workflow.ErrReleaseNotFound
		}
		return nil, err
	}
	return m.ToDef(), nil
}

// ListCurrentByProject 列出指定项目下所有根链的当前发布版本。
func (r *RootChainReleaseRepo) ListCurrentByProject(ctx context.Context, project string) ([]*workflow.RootChainReleaseDef, error) {
	var modelsList []models.RootChainReleaseModel
	err := r.db.WithContext(ctx).
		Where("project = ? AND is_current = ? and chain_id in (select chain_id from wf_root_chains where project = ?)", project, true, project).
		Find(&modelsList).Error
	if err != nil {
		return nil, err
	}
	defs := make([]*workflow.RootChainReleaseDef, 0, len(modelsList))
	for i := range modelsList {
		defs = append(defs, modelsList[i].ToDef())
	}
	return defs, nil
}

// HasReleases 判断指定根链是否存在发布记录。
func (r *RootChainReleaseRepo) HasReleases(ctx context.Context, project, chainID string) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).
		Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ?", project, chainID).
		Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// HasReleasesMap 批量判断一组根链是否存在发布记录，单次查询返回 chainID->是否有发布。
// 用于列表场景替代逐条 HasReleases 的 N+1 查询，根链数量大时显著降低 DB 往返。
func (r *RootChainReleaseRepo) HasReleasesMap(ctx context.Context, project string, chainIDs []string) (map[string]bool, error) {
	result := make(map[string]bool, len(chainIDs))
	if len(chainIDs) == 0 {
		return result, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).
		Model(&models.RootChainReleaseModel{}).
		Distinct("chain_id").
		Where("project = ? AND chain_id IN ?", project, chainIDs).
		Pluck("chain_id", &ids).Error
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		result[id] = true
	}
	return result, nil
}

// LatestVersionMap 查询项目下每条根链最新的发布版本号（不含已删除版本），单次查询返回 chainID->版本号。
func (r *RootChainReleaseRepo) LatestVersionMap(ctx context.Context, project string) (map[string]int, error) {
	var rows []struct {
		ChainID string
		Version int
	}
	err := r.db.WithContext(ctx).
		Model(&models.RootChainReleaseModel{}).
		Select("chain_id, MAX(version) AS version").
		Where("project = ?", project).
		Group("chain_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.ChainID] = row.Version
	}
	return out, nil
}

// MaxVersion 查询指定根链的最大发布版本号（无记录返回 0）。
// 注意：必须使用 Unscoped 统计“包含软删除”的所有行，否则删除最大版本号后会复用该版本号，
// 与 uk_project_chain_version 唯一索引冲突导致新发布插入失败。
func (r *RootChainReleaseRepo) MaxVersion(ctx context.Context, project, chainID string) (int, error) {
	var maxVer int
	err := r.db.WithContext(ctx).
		Unscoped().
		Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ?", project, chainID).
		Select("COALESCE(MAX(version), 0)").
		Scan(&maxVer).Error
	return maxVer, err
}

// DeleteByVersion 删除指定发布版本。
// 当前生效版本只有在它是该链仅剩的一条发布记录时才允许删除（删除后该链线上不再有生效版本）；
// 还有其他发布记录时返回 ErrReleaseInUse。稳定版本需先取消稳定标记。
func (r *RootChainReleaseRepo) DeleteByVersion(ctx context.Context, project, chainID string, version int) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var m models.RootChainReleaseModel
		if err := tx.Where("project = ? AND chain_id = ? AND version = ?", project, chainID, version).
			Take(&m).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return workflow.ErrReleaseNotFound
			}
			return err
		}
		if m.IsCurrent {
			var others int64
			if err := tx.Model(&models.RootChainReleaseModel{}).
				Where("project = ? AND chain_id = ? AND version <> ?", project, chainID, version).
				Count(&others).Error; err != nil {
				return err
			}
			if others > 0 {
				return workflow.ErrReleaseInUse
			}
		}
		if m.IsStable {
			return workflow.ErrReleaseStable
		}
		return tx.Where("project = ? AND chain_id = ? AND version = ?", project, chainID, version).
			Delete(&models.RootChainReleaseModel{}).Error
	})
}

// DeleteByVersions 在一个事务里批量删除指定发布版本，全部成功或全部不删：
// 任一版本不存在返回 ErrReleaseNotFound，含稳定版本返回 ErrReleaseStable，含当前生效版本返回 ErrReleaseInUse
// （批量删除不处理生效版本，仅剩一条生效版本时走单条删除）。错误信息里带上违规的版本号。
func (r *RootChainReleaseRepo) DeleteByVersions(ctx context.Context, project, chainID string, versions []int) error {
	if len(versions) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var list []models.RootChainReleaseModel
		if err := tx.Where("project = ? AND chain_id = ? AND version IN ?", project, chainID, versions).
			Find(&list).Error; err != nil {
			return err
		}
		found := make(map[int]models.RootChainReleaseModel, len(list))
		for _, m := range list {
			found[m.Version] = m
		}
		var missing, stable, current []string
		for _, v := range versions {
			m, ok := found[v]
			switch {
			case !ok:
				missing = append(missing, "v"+strconv.Itoa(v))
			case m.IsStable:
				stable = append(stable, "v"+strconv.Itoa(v))
			case m.IsCurrent:
				current = append(current, "v"+strconv.Itoa(v))
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%w: %s", workflow.ErrReleaseNotFound, strings.Join(missing, ", "))
		}
		if len(stable) > 0 {
			return fmt.Errorf("%w: %s", workflow.ErrReleaseStable, strings.Join(stable, ", "))
		}
		if len(current) > 0 {
			return fmt.Errorf("%w: %s", workflow.ErrReleaseInUse, strings.Join(current, ", "))
		}
		return tx.Where("project = ? AND chain_id = ? AND version IN ?", project, chainID, versions).
			Delete(&models.RootChainReleaseModel{}).Error
	})
}

// SetStable 标记 / 取消指定版本为线上稳定版本，同时更新稳定备注（取消时清空备注）。
func (r *RootChainReleaseRepo) SetStable(ctx context.Context, project, chainID string, version int, stable bool, note string) error {
	if !stable {
		note = ""
	}
	result := r.db.WithContext(ctx).Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ? AND version = ?", project, chainID, version).
		Updates(map[string]any{"is_stable": stable, "stable_note": note})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return workflow.ErrReleaseNotFound
	}
	return nil
}

// SetCurrent 将指定版本设为当前生产版本（同事务内清除同链其他版本的当前标记）。
func (r *RootChainReleaseRepo) SetCurrent(ctx context.Context, project, chainID string, version int) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.RootChainReleaseModel{}).
			Where("project = ? AND chain_id = ?", project, chainID).
			Update("is_current", false).Error; err != nil {
			return err
		}
		result := tx.Model(&models.RootChainReleaseModel{}).
			Where("project = ? AND chain_id = ? AND version = ?", project, chainID, version).
			Update("is_current", true)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return workflow.ErrReleaseNotFound
		}
		return nil
	})
}
