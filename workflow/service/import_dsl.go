package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/repo"
)

// archivedDraftSuffix 旧草稿存到发布记录时名称的后缀。
const archivedDraftSuffix = "（草稿）"

// ImportDraftResult 用粘贴的 DSL 更新草稿的结果。
type ImportDraftResult struct {
	ChainID string `json:"chain_id"`
	// ArchivedVersion 旧草稿存到发布记录的版本号；没有存档时为空
	ArchivedVersion string `json:"archived_version,omitempty"`
	// SameVersion 旧草稿和这个已有版本内容一致，没有重复存档
	SameVersion string `json:"same_version,omitempty"`
}

// ImportDraftDSL 先把当前草稿存到发布记录（新的主版本，状态为编辑中，不影响线上），再用粘贴的 DSL 更新草稿，两步在同一事务里。
// 粘贴内容和本项目的定义有差异时返回 ErrDSLNeedConfirm，confirmed=true 时放行。
func (s *WorkflowService) ImportDraftDSL(ctx context.Context, project, chainID, dsl string, confirmed bool) (*ImportDraftResult, error) {
	draft, err := s.rootChainRepo.GetByProjectID(ctx, project, chainID)
	if err != nil {
		return nil, err
	}
	req, def, diffs, err := s.dslBuilder.AssembleFromDSL(ctx, draft, dsl)
	if err != nil {
		return nil, err
	}
	if rootChainContentEqual(draft, newRelease(def, "")) {
		if len(diffs) > 0 {
			return nil, fmt.Errorf("%w: 以下改动和本项目的定义不同，会以本项目的定义为准，没有其它修改：\n%s", workflow.ErrInvalidDSL, strings.Join(diffs, "\n"))
		}
		return nil, fmt.Errorf("%w: 粘贴的内容和当前草稿一样，没有修改", workflow.ErrInvalidDSL)
	}
	err = s.checkParamOptions(ctx, project, req.NodeIDs, req.NodeParamOverrides, func() (string, error) {
		return draft.NodeParamOverrides, nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.checkRootChainCycle(ctx, def); err != nil {
		return nil, err
	}
	if len(diffs) > 0 && !confirmed {
		return nil, fmt.Errorf("%w: %s", workflow.ErrDSLNeedConfirm, strings.Join(diffs, "\n"))
	}

	result := &ImportDraftResult{ChainID: chainID}
	var archive *workflow.RootChainReleaseDef
	if draft.NodeIDs != "" || draft.SubChainIDs != "" { // 还没编排过的空草稿不存档
		used, err := s.releaseRepo.UsedVersions(ctx, project, chainID)
		if err != nil {
			return nil, fmt.Errorf("list used versions: %w", err)
		}
		same, err := s.releaseSameAsDraft(ctx, draft, used)
		if err != nil {
			return nil, err
		}
		if same != nil {
			result.SameVersion = same.Version
		} else {
			archive = newRelease(draft, workflow.NextMainReleaseVersion(used))
			archive.Name += archivedDraftSuffix
			archive.IsEditing = true
			result.ArchivedVersion = archive.Version
		}
	}
	// 读出草稿后又被别人保存过时拒绝，避免没存档的内容被覆盖
	def.BaseEditVersion = &draft.EditVersion
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if archive != nil {
			if err := repo.NewRootChainReleaseRepo(tx).Create(ctx, archive); err != nil {
				return fmt.Errorf("archive draft as v%s: %w", archive.Version, err)
			}
		}
		return repo.NewRootChainRepo(tx).Update(ctx, def)
	})
	if err != nil {
		return nil, err
	}
	log.Ctx(ctx).Info().
		Str("project", project).
		Str("chain_id", chainID).
		Str("archived_version", result.ArchivedVersion).
		Msg("root chain draft replaced by pasted dsl")
	return result, nil
}
