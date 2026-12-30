package repo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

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
		return workflow.CompareReleaseVersion(b.Version, a.Version)
	})
	defs := make([]*workflow.RootChainReleaseDef, 0, len(modelsList))
	for i := range modelsList {
		defs = append(defs, modelsList[i].ToDef())
	}
	return defs, nil
}

// GetByVersion 查询指定发布版本。
func (r *RootChainReleaseRepo) GetByVersion(ctx context.Context, project, chainID, version string) (*workflow.RootChainReleaseDef, error) {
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
func (r *RootChainReleaseRepo) GetByVersionUnscoped(ctx context.Context, project, chainID, version string) (*workflow.RootChainReleaseDef, error) {
	return (&RootChainReleaseRepo{db: r.db.Unscoped()}).GetByVersion(ctx, project, chainID, version)
}

// GetCurrent 查询当前生产环境使用的发布版本。
// 整行带 dsl_json 等大字段，参与排序会超出 sort_buffer_size（Error 1038），因此只在子查询里按 id 排序，再按主键取整行；
// 正常只有一条生效记录；万一有多条，取生效时间最新的（没有生效时间的排最后，再按 id 取最新）。
func (r *RootChainReleaseRepo) GetCurrent(ctx context.Context, project, chainID string) (*workflow.RootChainReleaseDef, error) {
	var m models.RootChainReleaseModel
	currentID := r.db.WithContext(ctx).
		Model(&models.RootChainReleaseModel{}).
		Select("id").
		Where("project = ? AND chain_id = ? AND is_current = ?", project, chainID, true).
		Order("effective_at DESC, id DESC").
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

// ListCurrentByProject 列出指定项目下所有根链的当前发布版本；同一根链万一有多条生效记录，与 GetCurrent 一样只取生效时间最新的。
func (r *RootChainReleaseRepo) ListCurrentByProject(ctx context.Context, project string) ([]*workflow.RootChainReleaseDef, error) {
	var modelsList []models.RootChainReleaseModel
	err := r.db.WithContext(ctx).
		Where("project = ? AND is_current = ? and chain_id in (select chain_id from wf_root_chains where project = ?)", project, true, project).
		Find(&modelsList).Error
	if err != nil {
		return nil, err
	}
	latest := latestEffective(modelsList)
	defs := make([]*workflow.RootChainReleaseDef, 0, len(latest))
	for i := range modelsList {
		if m := &modelsList[i]; latest[m.ChainID] == m {
			defs = append(defs, m.ToDef())
		}
	}
	return defs, nil
}

// EnsureEffective 指定根链没有生效版本时，把生效时间最新的版本设为生效并返回版本号；都没有生效时间的，取版本号最大的。
// prefer 非空时优先选这个版本（发布时传刚发布的版本）。编辑中的版本不参与；已有生效版本或没有可用版本时不改动，返回空串。
func (r *RootChainReleaseRepo) EnsureEffective(ctx context.Context, project, chainID, prefer string) (string, error) {
	version := ""
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []models.RootChainReleaseModel
		// 锁住该链全部版本再判断：多个实例同时启动，或同时有人在页面上设为生效时，不会互相覆盖
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "version", "is_current", "is_editing", "effective_at").
			Where("project = ? AND chain_id = ?", project, chainID).
			Find(&rows).Error; err != nil {
			return err
		}
		var latest *models.RootChainReleaseModel
		for i := range rows {
			m := &rows[i]
			if m.IsCurrent {
				return nil
			}
			if m.IsEditing {
				continue
			}
			if latest == nil || m.Version == prefer || (latest.Version != prefer && preferAsEffective(m, latest)) {
				latest = m
			}
		}
		if latest == nil {
			return nil
		}
		version = latest.Version
		return tx.Model(&models.RootChainReleaseModel{}).Where("id = ?", latest.ID).
			Updates(map[string]any{"is_current": true, "effective_at": time.Now()}).Error
	})
	if err != nil {
		return "", err
	}
	return version, nil
}

// preferAsEffective 没有生效版本时，判断 a 是否比 b 更应该设为生效：先比生效时间，都没有生效时间的比版本号。
func preferAsEffective(a, b *models.RootChainReleaseModel) bool {
	if a.EffectiveAt == nil && b.EffectiveAt == nil {
		return workflow.CompareReleaseVersion(a.Version, b.Version) > 0
	}
	return effectiveLater(a, b)
}

// latestEffective 从生效记录里给每条根链选出生效时间最新的一条，返回 chainID->记录。
func latestEffective(rows []models.RootChainReleaseModel) map[string]*models.RootChainReleaseModel {
	latest := make(map[string]*models.RootChainReleaseModel, len(rows))
	for i := range rows {
		m := &rows[i]
		if old := latest[m.ChainID]; old == nil || effectiveLater(m, old) {
			latest[m.ChainID] = m
		}
	}
	return latest
}

// effectiveLater 判断 a 是否比 b 更晚生效，顺序与 GetCurrent 的 effective_at DESC, id DESC 一致。
func effectiveLater(a, b *models.RootChainReleaseModel) bool {
	switch {
	case a.EffectiveAt == nil && b.EffectiveAt == nil:
		return a.ID > b.ID
	case a.EffectiveAt == nil || b.EffectiveAt == nil:
		return b.EffectiveAt == nil
	case a.EffectiveAt.Equal(*b.EffectiveAt):
		return a.ID > b.ID
	}
	return a.EffectiveAt.After(*b.EffectiveAt)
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

// EffectiveVersionMap 查询项目下每条根链当前生效的版本号，单次查询返回 chainID->版本号，没有生效版本的不在结果里。
// 万一有多条生效记录，与 GetCurrent 一样取生效时间最新的。
func (r *RootChainReleaseRepo) EffectiveVersionMap(ctx context.Context, project string) (map[string]string, error) {
	var rows []models.RootChainReleaseModel
	err := r.db.WithContext(ctx).
		Select("id", "chain_id", "version", "effective_at").
		Where("project = ? AND is_current = ?", project, true).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	latest := latestEffective(rows)
	out := make(map[string]string, len(latest))
	for chainID, m := range latest {
		out[chainID] = m.Version
	}
	return out, nil
}

// UsedVersions 列出指定根链用过的版本号，用来计算新版本号：库里的全部记录（含软删除的），
// 加上计数列记下的、已彻底删除的最大版本号（见 rememberVersions）。
func (r *RootChainReleaseRepo) UsedVersions(ctx context.Context, project, chainID string) ([]string, error) {
	db := r.db.WithContext(ctx)
	// 先查发布记录再查根链计数：反过来的话，两次查询之间删掉的版本两边都看不到
	var rows []models.RootChainReleaseModel
	if err := db.Unscoped().Select("version", "last_sub_no").
		Where("project = ? AND chain_id = ?", project, chainID).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	var chainNos []int
	if err := db.Model(&models.RootChainModel{}).
		Where("project = ? AND chain_id = ?", project, chainID).
		Pluck("last_release_no", &chainNos).Error; err != nil {
		return nil, fmt.Errorf("query last_release_no: %w", err)
	}
	var versions []string
	for _, m := range rows {
		versions = append(versions, m.Version)
		if m.LastSubNo > 0 {
			versions = append(versions, m.Version+"."+strconv.Itoa(m.LastSubNo))
		}
	}
	for _, no := range chainNos {
		if no > 0 {
			versions = append(versions, strconv.Itoa(no))
		}
	}
	return versions, nil
}

// DeleteByVersion 删除指定发布版本。
// 当前生效版本要等该链其他版本（不含它的上级版本）都删完才允许删除（删除后该链线上不再有生效版本）；
// 还有其他发布记录时返回 ErrReleaseInUse。稳定版本需先取消稳定标记，还有子版本时返回 ErrReleaseHasChildren。
func (r *RootChainReleaseRepo) DeleteByVersion(ctx context.Context, project, chainID, version string) error {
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
			var existing []string
			if err := tx.Model(&models.RootChainReleaseModel{}).
				Where("project = ? AND chain_id = ? AND version <> ?", project, chainID, version).
				Pluck("version", &existing).Error; err != nil {
				return err
			}
			// 上级版本（20.1 的 20）要等子版本删完才能删，不算其他版本，否则互相卡住都删不掉
			if slices.ContainsFunc(existing, func(v string) bool { return !strings.HasPrefix(version, v+".") }) {
				return workflow.ErrReleaseInUse
			}
		}
		if m.IsStable {
			return workflow.ErrReleaseStable
		}
		return deleteReleases(tx, project, chainID, []string{version})
	})
}

// deleteReleases 删除发布版本：未生效、未标记稳定、不在编辑中的彻底删除（不可恢复），其余只置 deleted_at。
// 状态写在删除条件里而不是先查后删，避免并发改了状态的版本被彻底删掉。
func deleteReleases(tx *gorm.DB, project, chainID string, versions []string) error {
	if err := checkNoSubReleases(tx, project, chainID, versions); err != nil {
		return err
	}
	if err := rememberVersions(tx, project, chainID, versions); err != nil {
		return err
	}
	if err := tx.Unscoped().
		Where("project = ? AND chain_id = ? AND version IN ? AND is_current = ? AND is_stable = ? AND is_editing = ?",
			project, chainID, versions, false, false, false).
		Delete(&models.RootChainReleaseModel{}).Error; err != nil {
		return err
	}
	return tx.Where("project = ? AND chain_id = ? AND version IN ?", project, chainID, versions).
		Delete(&models.RootChainReleaseModel{}).Error
}

// checkNoSubReleases 还有子版本的版本不能删除（子版本也在本次删除列表里的除外）：子版本序号记在上级这一行，先删上级会丢。
func checkNoSubReleases(tx *gorm.DB, project, chainID string, versions []string) error {
	var remaining []string
	if err := tx.Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ? AND version NOT IN ?", project, chainID, versions).
		Pluck("version", &remaining).Error; err != nil {
		return fmt.Errorf("list remaining releases: %w", err)
	}
	var parents []string
	for _, v := range versions {
		if slices.ContainsFunc(remaining, func(r string) bool { return strings.HasPrefix(r, v+".") }) {
			parents = append(parents, "v"+v)
		}
	}
	if len(parents) > 0 {
		return fmt.Errorf("%w: %s", workflow.ErrReleaseHasChildren, strings.Join(parents, ", "))
	}
	return nil
}

// rememberVersions 删除前把版本号记到上级的计数列（主版本记在根链，子版本记在上级版本，只增不减），彻底删除后不会被重用。
func rememberVersions(tx *gorm.DB, project, chainID string, versions []string) error {
	last := make(map[string]int, len(versions)) // 上级版本 -> 本次删除的最大序号
	for _, v := range versions {
		parent, no, err := workflow.SplitReleaseVersion(v)
		if err != nil {
			return fmt.Errorf("parse release version %s: %w", v, err)
		}
		last[parent] = max(last[parent], no)
	}
	for parent, no := range last {
		var err error
		if parent == "" {
			err = tx.Model(&models.RootChainModel{}).
				Where("project = ? AND chain_id = ?", project, chainID).
				UpdateColumn("last_release_no", gorm.Expr("GREATEST(last_release_no, ?)", no)).Error
		} else {
			err = tx.Unscoped().Model(&models.RootChainReleaseModel{}).
				Where("project = ? AND chain_id = ? AND version = ?", project, chainID, parent).
				UpdateColumn("last_sub_no", gorm.Expr("GREATEST(last_sub_no, ?)", no)).Error
		}
		if err != nil {
			return fmt.Errorf("remember last version under %q: %w", parent, err)
		}
	}
	return nil
}

// DeleteByVersions 在一个事务里批量删除指定发布版本，全部成功或全部不删：
// 任一版本不存在返回 ErrReleaseNotFound，含稳定版本返回 ErrReleaseStable，含当前生效版本返回 ErrReleaseInUse
// （批量删除不处理生效版本，仅剩一条生效版本时走单条删除），还有子版本没选中返回 ErrReleaseHasChildren。错误信息里带上违规的版本号。
func (r *RootChainReleaseRepo) DeleteByVersions(ctx context.Context, project, chainID string, versions []string) error {
	if len(versions) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var list []models.RootChainReleaseModel
		if err := tx.Where("project = ? AND chain_id = ? AND version IN ?", project, chainID, versions).
			Find(&list).Error; err != nil {
			return err
		}
		found := make(map[string]models.RootChainReleaseModel, len(list))
		for _, m := range list {
			found[m.Version] = m
		}
		var missing, stable, current []string
		for _, v := range versions {
			m, ok := found[v]
			switch {
			case !ok:
				missing = append(missing, "v"+v)
			case m.IsStable:
				stable = append(stable, "v"+v)
			case m.IsCurrent:
				current = append(current, "v"+v)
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
		return deleteReleases(tx, project, chainID, versions)
	})
}

// UpdateContent 直接修改一个发布版本的内容，并置为编辑中。base 为修改前读到的版本，published_at 作乐观锁；
// 条件里同时要求未生效、未标记稳定，避免与「设为生效」「标记稳定」并发时改到线上内容。
func (r *RootChainReleaseRepo) UpdateContent(ctx context.Context, base, def *workflow.RootChainReleaseDef) error {
	result := r.db.WithContext(ctx).Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ? AND version = ? AND published_at = ? AND is_current = ? AND is_stable = ?",
			base.Project, base.ChainID, base.Version, base.PublishedAt, false, false).
		Updates(map[string]any{
			"name":                    def.Name,
			"description":             def.Description,
			"dsl_json":                def.DSLJSON,
			"node_ids":                def.NodeIDs,
			"sub_chain_ids":           def.SubChainIDs,
			"connections_data":        def.ConnectionsData,
			"node_param_overrides":    def.NodeParamOverrides,
			"node_collapse_overrides": def.NodeCollapseOverrides,
			"root_responses":          def.RootResponses,
			"is_editing":              true,
			"published_at":            def.PublishedAt,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("%w: v%s 已被设为生效、标记稳定或被其他人修改，请重新打开后再改", workflow.ErrReleaseLocked, base.Version)
	}
	return nil
}

// FinishEditing 把编辑中的版本重新发布，版本号不变，不切换当前生效版本。
func (r *RootChainReleaseRepo) FinishEditing(ctx context.Context, project, chainID, version string, publishedAt time.Time) error {
	result := r.db.WithContext(ctx).Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ? AND version = ? AND is_editing = ?", project, chainID, version, true).
		Updates(map[string]any{"is_editing": false, "published_at": publishedAt})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("%w: v%s 不是编辑中的版本，请刷新后再试", workflow.ErrReleaseLocked, version)
	}
	return nil
}

// notUpdatedErr 设为生效 / 标记稳定没有更新到记录时，区分版本正在编辑中和版本不存在。
func notUpdatedErr(tx *gorm.DB, project, chainID, version string) error {
	var n int64
	err := tx.Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ? AND version = ? AND is_editing = ?", project, chainID, version, true).
		Count(&n).Error
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: v%s 正在编辑中，请先发布", workflow.ErrReleaseLocked, version)
	}
	return workflow.ErrReleaseNotFound
}

// SetStable 标记 / 取消指定版本为线上稳定版本，同时更新稳定备注（取消时清空备注）。
func (r *RootChainReleaseRepo) SetStable(ctx context.Context, project, chainID, version string, stable bool, note string) error {
	if !stable {
		note = ""
	}
	db := r.db.WithContext(ctx)
	// 编辑中的版本不会是稳定版本，标记和取消用同一条件
	result := db.Model(&models.RootChainReleaseModel{}).
		Where("project = ? AND chain_id = ? AND version = ? AND is_editing = ?", project, chainID, version, false).
		Updates(map[string]any{"is_stable": stable, "stable_note": note})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return notUpdatedErr(db, project, chainID, version)
	}
	return nil
}

// SetCurrent 将指定版本设为当前生产版本（同事务内清除同链其他版本的当前标记）；编辑中的版本返回 ErrReleaseLocked。
func (r *RootChainReleaseRepo) SetCurrent(ctx context.Context, project, chainID, version string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.RootChainReleaseModel{}).
			Where("project = ? AND chain_id = ?", project, chainID).
			Update("is_current", false).Error; err != nil {
			return err
		}
		result := tx.Model(&models.RootChainReleaseModel{}).
			Where("project = ? AND chain_id = ? AND version = ? AND is_editing = ?", project, chainID, version, false).
			Updates(map[string]any{"is_current": true, "effective_at": time.Now()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return notUpdatedErr(tx, project, chainID, version)
		}
		return nil
	})
}
