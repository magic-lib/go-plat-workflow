package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// FillNodeParamOptions 给节点补上参数可选值（ParamOptions，取自节点引用的 Activity 参数定义，不入库）。
func (s *WorkflowService) FillNodeParamOptions(ctx context.Context, project string, nodes []*workflow.NodeDef) error {
	if len(nodes) == 0 {
		return nil
	}
	activities, err := s.activityRepo.List(ctx, project)
	if err != nil {
		return fmt.Errorf("list activities: %w", err)
	}
	options := make(map[string]map[string][]string)
	for _, a := range activities {
		if opts := workflow.ActivityParamOptions(a.Arguments); opts != nil {
			options[workflow.ActivityOptionKey(a.ActNamespace, a.ActName)] = opts
		}
	}
	for _, n := range nodes {
		n.ParamOptions = n.ResolveParamOptions(options)
	}
	return nil
}

// checkParamOptions 保存链前检查：设置了可选值的参数，新填的固定值必须在列表里。
// savedOverrides 返回本链上次保存的 node_param_overrides，仅在发现不合规的值时才查询，用于放行旧值。
func (s *WorkflowService) checkParamOptions(ctx context.Context, project string, instanceIDs []string,
	overrides map[string]map[string]any, savedOverrides func() (string, error)) error {
	if len(overrides) == 0 {
		return nil
	}
	nodes, err := s.nodeRepo.List(ctx, project, "", false)
	if err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	if err := s.FillNodeParamOptions(ctx, project, nodes); err != nil {
		return err
	}
	nodeOptions := make(map[string]map[string][]string)
	for _, n := range nodes {
		if len(n.ParamOptions) > 0 {
			nodeOptions[n.NodeID] = n.ParamOptions
		}
	}
	violations := workflow.FindParamOptionViolations(instanceIDs, overrides, nodeOptions)
	if len(violations) == 0 {
		return nil
	}
	saved, err := savedOverrides()
	if err != nil {
		return err
	}
	return workflow.ParamOptionViolationError(workflow.ExcludeSavedViolations(violations, saved))
}

// savedRootChainOverrides 根链草稿上次保存的参数配置；根链还不存在时返回空串。
func (s *WorkflowService) savedRootChainOverrides(ctx context.Context, project, chainID string) (string, error) {
	def, err := s.rootChainRepo.GetByProjectID(ctx, project, chainID)
	if errors.Is(err, workflow.ErrRootChainNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get root chain %s: %w", chainID, err)
	}
	return def.NodeParamOverrides, nil
}

// savedSubChainOverrides 子链上次保存的参数配置；子链还不存在时返回空串。
func (s *WorkflowService) savedSubChainOverrides(ctx context.Context, project, chainID string) (string, error) {
	if chainID == "" {
		return "", nil
	}
	def, err := s.subChainRepo.GetByID(ctx, project, chainID)
	if errors.Is(err, workflow.ErrSubChainNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get sub chain %s: %w", chainID, err)
	}
	return def.NodeParamOverrides, nil
}
