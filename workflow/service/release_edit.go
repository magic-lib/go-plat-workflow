package service

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/builder"
)

// ReleaseEditView 编辑发布版本时编排页需要的数据：来源版本快照 + 根链业务键 + 默认的新版本号。
type ReleaseEditView struct {
	*workflow.RootChainReleaseDef
	ChainKey string `json:"chain_key"`
	// NextVersionNo 默认的新版本号（30.1、30.1.1）
	NextVersionNo string `json:"next_version_no"`
}

// GetReleaseForEdit 取发布版本供编排页编辑，路由条件和节点名称按快照当时生效的值返回。
func (s *WorkflowService) GetReleaseForEdit(ctx context.Context, project, chainID, version string) (*ReleaseEditView, error) {
	root, err := s.rootChainRepo.GetByProjectID(ctx, project, chainID)
	if err != nil {
		return nil, err
	}
	base, err := s.releaseRepo.GetByVersion(ctx, project, chainID, version)
	if err != nil {
		return nil, err
	}
	switches, names, err := builder.ReleaseOverrides(base)
	if err != nil {
		return nil, err
	}
	base.NodeSwitchOverrides, base.NodeNameOverrides = mustJSON(switches), mustJSON(names)
	used, err := s.releaseRepo.UsedVersions(ctx, project, chainID)
	if err != nil {
		return nil, fmt.Errorf("list used versions: %w", err)
	}
	next, err := workflow.NextSubReleaseVersion(version, used)
	if err != nil {
		return nil, err
	}
	return &ReleaseEditView{
		RootChainReleaseDef: base,
		ChainKey:            root.ChainKey,
		NextVersionNo:       next,
	}, nil
}

// assembleEdited 以发布版本 baseVersion 为底组装编排页提交的内容，并做发布前校验。
// openedAt 为编排页打开时该版本的发布时间，与库里不一致说明期间被其他人改过，拒绝提交；nil 不校验。
func (s *WorkflowService) assembleEdited(ctx context.Context, req *workflow.BuildRequest, baseVersion string, openedAt *time.Time) (*workflow.RootChainReleaseDef, *workflow.RootChainDef, error) {
	base, err := s.releaseRepo.GetByVersion(ctx, req.Project, req.ChainID, baseVersion)
	if err != nil {
		return nil, nil, err
	}
	if openedAt != nil && !openedAt.Equal(base.PublishedAt) {
		return nil, nil, fmt.Errorf("%w: v%s 打开后已被修改或发布，请重新打开后再改", workflow.ErrReleaseLocked, baseVersion)
	}
	err = s.checkParamOptions(ctx, req.Project, req.NodeIDs, req.NodeParamOverrides, func() (string, error) {
		return base.NodeParamOverrides, nil
	})
	if err != nil {
		return nil, nil, err
	}
	req.BaseRelease = base
	def, err := s.dslBuilder.Assemble(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	if rootChainContentEqual(def, base) {
		return nil, nil, fmt.Errorf("%w: 内容和 v%s 完全一致，没有修改", workflow.ErrInvalidReleaseVersion, baseVersion)
	}
	if err := s.checkPublishDSL(ctx, req.Project, req.ChainID, def.DSLJSON); err != nil {
		return nil, nil, err
	}
	return base, def, nil
}

// UpdateRelease 直接修改发布版本的内容，版本号不变，保存后为编辑中。当前生效和标记稳定的版本不能修改，只能发布为子版本。
func (s *WorkflowService) UpdateRelease(ctx context.Context, req *workflow.BuildRequest, version string, openedAt *time.Time) (*workflow.RootChainReleaseDef, error) {
	cur, err := s.releaseRepo.GetByVersion(ctx, req.Project, req.ChainID, version)
	if err != nil {
		return nil, err
	}
	if cur.IsCurrent || cur.IsStable {
		return nil, fmt.Errorf("%w: v%s 是当前生效或稳定版本，不能直接修改，请发布为新版本", workflow.ErrReleaseLocked, version)
	}
	base, def, err := s.assembleEdited(ctx, req, version, openedAt)
	if err != nil {
		return nil, err
	}
	release := newRelease(def, version)
	release.IsEditing = true
	// published_at 列精度为毫秒，截断后返回给前端的值才能和库里一致
	release.PublishedAt = release.PublishedAt.Truncate(time.Millisecond)
	if err := s.releaseRepo.UpdateContent(ctx, base, release); err != nil {
		return nil, err
	}
	log.Ctx(ctx).Info().
		Str("project", req.Project).
		Str("chain_id", req.ChainID).
		Str("version", version).
		Msg("root chain release content updated")
	return release, nil
}

// FinishReleaseEditing 把编辑中的版本重新发布，版本号不变；该根链还没有生效版本时直接生效，已有的不切换。
func (s *WorkflowService) FinishReleaseEditing(ctx context.Context, project, chainID, version string) (*workflow.RootChainReleaseDef, error) {
	release, err := s.releaseRepo.GetByVersion(ctx, project, chainID, version)
	if err != nil {
		return nil, err
	}
	if err := s.checkPublishDSL(ctx, project, chainID, release.DSLJSON); err != nil {
		return nil, err
	}
	if err := s.releaseRepo.FinishEditing(ctx, project, chainID, version, time.Now()); err != nil {
		return nil, err
	}
	log.Ctx(ctx).Info().
		Str("project", project).
		Str("chain_id", chainID).
		Str("version", version).
		Msg("root chain release editing finished")
	if release, err = s.releaseRepo.GetByVersion(ctx, project, chainID, version); err != nil {
		return nil, err
	}
	s.activateIfNoneEffective(ctx, release)
	return release, nil
}

// PublishEditedRelease 编辑发布版本 baseVersion 后发布为它的子版本。versionNo 为用户填写的版本号，空则自动取下一个。
// editing=true 时新版本为编辑中，用于在生效和稳定版本上保存修改：改动存到子版本，来源版本不变。
// 只新增一条发布记录：不改来源版本、不改草稿，也不切换当前生效版本（来源可能是很旧的版本，切换需用户另外确认）；
// 该根链还没有生效版本时，发布的版本直接生效（编辑中的除外）。
func (s *WorkflowService) PublishEditedRelease(ctx context.Context, req *workflow.BuildRequest, baseVersion, versionNo string, editing bool, openedAt *time.Time) (*workflow.RootChainReleaseDef, error) {
	used, err := s.releaseRepo.UsedVersions(ctx, req.Project, req.ChainID)
	if err != nil {
		return nil, fmt.Errorf("list used versions: %w", err)
	}
	var version string
	if versionNo == "" {
		version, err = workflow.NextSubReleaseVersion(baseVersion, used)
	} else if version, err = workflow.ParseReleaseVersion(versionNo); err == nil {
		err = workflow.CheckSubReleaseVersion(baseVersion, version, used)
	}
	if err != nil {
		return nil, err
	}
	_, def, err := s.assembleEdited(ctx, req, baseVersion, openedAt)
	if err != nil {
		return nil, err
	}

	release := newRelease(def, version)
	release.IsEditing = editing
	if err := s.releaseRepo.Create(ctx, release); err != nil {
		return nil, fmt.Errorf("create release v%s: %w", version, err)
	}
	if !editing {
		s.activateIfNoneEffective(ctx, release)
	}
	log.Ctx(ctx).Info().
		Str("project", req.Project).
		Str("chain_id", req.ChainID).
		Str("base_version", baseVersion).
		Str("version", version).
		Msg("root chain release edited and published")
	return release, nil
}

// newRelease 用根链定义生成发布快照，默认不生效。
func newRelease(def *workflow.RootChainDef, version string) *workflow.RootChainReleaseDef {
	return &workflow.RootChainReleaseDef{
		Project:               def.Project,
		ChainID:               def.ChainID,
		Version:               version,
		Name:                  def.Name,
		Description:           def.Description,
		DSLJSON:               def.DSLJSON,
		NodeIDs:               def.NodeIDs,
		SubChainIDs:           def.SubChainIDs,
		ConnectionsData:       def.ConnectionsData,
		NodeParamOverrides:    def.NodeParamOverrides,
		NodeSwitchOverrides:   def.NodeSwitchOverrides,
		NodeNameOverrides:     def.NodeNameOverrides,
		NodeCollapseOverrides: def.NodeCollapseOverrides,
		RootResponses:         def.RootResponses,
		PublishedAt:           time.Now(),
	}
}
