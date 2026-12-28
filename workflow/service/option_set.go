package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// ListOptionSets 列出项目下的公共可选值，带上引用它的 Activity 参数。
func (s *WorkflowService) ListOptionSets(ctx context.Context, project string) ([]*workflow.OptionSetDef, error) {
	sets, err := s.optionSetRepo.List(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list option sets: %w", err)
	}
	activities, err := s.activityRepo.List(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	fillOptionSetRefs(sets, activities)
	return sets, nil
}

// CreateOptionSet 新增公共可选值。
func (s *WorkflowService) CreateOptionSet(ctx context.Context, def *workflow.OptionSetDef) error {
	if err := def.Normalize(); err != nil {
		return err
	}
	sets, err := s.optionSetRepo.List(ctx, def.Project)
	if err != nil {
		return fmt.Errorf("list option sets: %w", err)
	}
	for _, set := range sets {
		// 数据库唯一索引不区分大小写
		if strings.EqualFold(set.Key, def.Key) {
			return fmt.Errorf("%w：key %s 已存在，请换一个", workflow.ErrOptionSetInvalid, set.Key)
		}
	}
	return s.optionSetRepo.Create(ctx, def)
}

// UpdateOptionSet 修改公共可选值。去掉的值仍在链里使用时返回 ErrOptionSetValueInUse 并列出位置，
// confirmed=true 表示用户已确认，直接保存；链里已选的值不会跟着变。
func (s *WorkflowService) UpdateOptionSet(ctx context.Context, def *workflow.OptionSetDef, confirmed bool) error {
	if err := def.Normalize(); err != nil {
		return err
	}
	sets, err := s.optionSetRepo.List(ctx, def.Project)
	if err != nil {
		return fmt.Errorf("list option sets: %w", err)
	}
	idx := slices.IndexFunc(sets, func(set *workflow.OptionSetDef) bool { return set.Key == def.Key })
	if idx < 0 {
		return workflow.ErrOptionSetNotFound
	}
	if !confirmed {
		newSets := slices.Clone(sets)
		newSets[idx] = def
		used, err := s.findInvalidatedValues(ctx, def.Project, sets, newSets)
		if err != nil {
			return err
		}
		if len(used) > 0 {
			return fmt.Errorf("%w：\n%s", workflow.ErrOptionSetValueInUse, strings.Join(used, "\n"))
		}
	}
	return s.optionSetRepo.Update(ctx, def)
}

// DeleteOptionSet 删除公共可选值，仍被 Activity 引用时不能删除。
func (s *WorkflowService) DeleteOptionSet(ctx context.Context, project, key string) error {
	sets, err := s.ListOptionSets(ctx, project)
	if err != nil {
		return err
	}
	for _, set := range sets {
		if set.Key != key || len(set.Refs) == 0 {
			continue
		}
		refs := make([]string, 0, len(set.Refs))
		for _, r := range set.Refs {
			refs = append(refs, r.ActivityID+" 的参数 "+r.ParamKey)
		}
		return fmt.Errorf("%w：%s", workflow.ErrOptionSetReferenced, strings.Join(refs, "、"))
	}
	return s.optionSetRepo.Delete(ctx, project, key)
}

// checkActivityOptionRefs 保存 Activity 前检查引用的公共可选值都存在。
func (s *WorkflowService) checkActivityOptionRefs(ctx context.Context, def *workflow.ActivityDef) error {
	refs := workflow.ActivityOptionRefs(def.Arguments)
	if len(refs) == 0 {
		return nil
	}
	sets, err := s.optionSetRepo.List(ctx, def.Project)
	if err != nil {
		return fmt.Errorf("list option sets: %w", err)
	}
	values := optionSetValues(sets)
	for param, keys := range refs {
		for _, key := range keys {
			if _, ok := values[key]; !ok {
				return fmt.Errorf("%w：参数 %s 引用的 %s", workflow.ErrOptionSetNotFound, param, key)
			}
		}
	}
	return nil
}

// findInvalidatedValues 找出公共可选值从 oldSets 改成 newSets 后不再可选、但链里仍在用的值，
// 检查根链草稿、子链和各根链当前生效的发布版本。
func (s *WorkflowService) findInvalidatedValues(ctx context.Context, project string, oldSets, newSets []*workflow.OptionSetDef) ([]string, error) {
	activities, err := s.activityRepo.List(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	nodes, err := s.nodeRepo.List(ctx, project, "", false)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	fillNodeParamOptions(nodes, activities, oldSets)
	oldOptions := nodeParamOptions(nodes)
	fillNodeParamOptions(nodes, activities, newSets)
	newOptions := nodeParamOptions(nodes)

	var used []string
	collect := func(title, nodeIDs, overridesJSON string) error {
		if overridesJSON == "" {
			return nil
		}
		var overrides map[string]map[string]any
		if err := json.Unmarshal([]byte(overridesJSON), &overrides); err != nil {
			return fmt.Errorf("parse param overrides of %s: %w", title, err)
		}
		count := make(map[string]int)
		for _, v := range workflow.FindNewlyInvalidValues(splitCSV(nodeIDs), overrides, oldOptions, newOptions) {
			count[v.Value]++
		}
		if len(count) == 0 {
			return nil
		}
		values := make([]string, 0, len(count))
		for value, n := range count {
			values = append(values, fmt.Sprintf("「%s」%d 处", value, n))
		}
		sort.Strings(values)
		used = append(used, title+"："+strings.Join(values, "、"))
		return nil
	}

	roots, err := s.rootChainRepo.List(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list root chains: %w", err)
	}
	for _, c := range roots {
		if err := collect("根链 "+c.ChainID+" "+c.Name+"（草稿）", c.NodeIDs, c.NodeParamOverrides); err != nil {
			return nil, err
		}
	}
	releases, err := s.releaseRepo.ListCurrentByProject(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list current releases: %w", err)
	}
	for _, c := range releases {
		if err := collect("根链 "+c.ChainID+" "+c.Name+"（生效版本 v"+c.Version+"）", c.NodeIDs, c.NodeParamOverrides); err != nil {
			return nil, err
		}
	}
	subs, err := s.subChainRepo.List(ctx, project, false)
	if err != nil {
		return nil, fmt.Errorf("list sub chains: %w", err)
	}
	for _, c := range subs {
		if err := collect("子链 "+c.ChainID+" "+c.Name, c.NodeIDs, c.NodeParamOverrides); err != nil {
			return nil, err
		}
	}
	return used, nil
}

// optionSetValues 公共可选值 key -> 可选值列表
func optionSetValues(sets []*workflow.OptionSetDef) map[string][]string {
	out := make(map[string][]string, len(sets))
	for _, set := range sets {
		out[set.Key] = set.Options
	}
	return out
}

// fillNodeParamOptions 按 Activity 的参数定义算出各节点参数的可选值和组
func fillNodeParamOptions(nodes []*workflow.NodeDef, activities []*workflow.ActivityDef, sets []*workflow.OptionSetDef) {
	values := optionSetValues(sets)
	options := make(map[string]map[string][]string)
	groups := make(map[string]map[string][]workflow.OptionGroup)
	for _, a := range activities {
		key := workflow.ActivityOptionKey(a.ActNamespace, a.ActName)
		if opts := workflow.ResolveActivityParamOptions(a.Arguments, values); opts != nil {
			options[key] = opts
		}
		if g := workflow.ResolveActivityOptionGroups(a.Arguments, sets); g != nil {
			groups[key] = g
		}
	}
	for _, n := range nodes {
		n.ParamOptions = n.ResolveParamOptions(options)
		n.ParamOptionGroups = n.ResolveParamOptionGroups(groups, n.ParamOptions)
	}
}

// nodeParamOptions 取出各节点已算好的可选值
func nodeParamOptions(nodes []*workflow.NodeDef) workflow.NodeParamOptions {
	out := workflow.NodeParamOptions{
		Options: make(map[string]map[string][]string),
		Groups:  make(map[string]map[string][]workflow.OptionGroup),
	}
	for _, n := range nodes {
		if len(n.ParamOptions) > 0 {
			out.Options[n.NodeID] = n.ParamOptions
		}
		if len(n.ParamOptionGroups) > 0 {
			out.Groups[n.NodeID] = n.ParamOptionGroups
		}
	}
	return out
}

func fillOptionSetRefs(sets []*workflow.OptionSetDef, activities []*workflow.ActivityDef) {
	refs := make(map[string][]workflow.OptionSetRef)
	for _, a := range activities {
		for param, keys := range workflow.ActivityOptionRefs(a.Arguments) {
			for _, key := range keys {
				refs[key] = append(refs[key], workflow.OptionSetRef{ActivityID: a.ActivityID, Name: a.Name, ParamKey: param})
			}
		}
	}
	for _, set := range sets {
		set.Refs = refs[set.Key]
		if set.Refs == nil {
			set.Refs = []workflow.OptionSetRef{}
		}
		sort.Slice(set.Refs, func(i, j int) bool {
			if set.Refs[i].ActivityID != set.Refs[j].ActivityID {
				return set.Refs[i].ActivityID < set.Refs[j].ActivityID
			}
			return set.Refs[i].ParamKey < set.Refs[j].ParamKey
		})
	}
}
