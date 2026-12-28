package service

import (
	"context"
	"encoding/json"
	"fmt"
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
	oldSets := optionSetValues(sets)
	if _, ok := oldSets[def.Key]; !ok {
		return workflow.ErrOptionSetNotFound
	}
	if !confirmed {
		newSets := optionSetValues(sets)
		newSets[def.Key] = def.Options
		used, err := s.findInvalidatedValues(ctx, def.Project, oldSets, newSets)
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
	for param, key := range refs {
		if _, ok := values[key]; !ok {
			return fmt.Errorf("%w：参数 %s 引用的 %s", workflow.ErrOptionSetNotFound, param, key)
		}
	}
	return nil
}

// findInvalidatedValues 找出公共可选值从 oldSets 改成 newSets 后不再可选、但链里仍在用的值，
// 检查根链草稿、子链和各根链当前生效的发布版本。
func (s *WorkflowService) findInvalidatedValues(ctx context.Context, project string, oldSets, newSets map[string][]string) ([]string, error) {
	activities, err := s.activityRepo.List(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	nodes, err := s.nodeRepo.List(ctx, project, "", false)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	oldOptions, newOptions := nodeOptionMap(nodes, activities, oldSets), nodeOptionMap(nodes, activities, newSets)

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

// activityOptionMap 各 Activity 参数的可选值，引用公共可选值的已换成实际列表；key 为 ActivityOptionKey。
func activityOptionMap(activities []*workflow.ActivityDef, sets map[string][]string) map[string]map[string][]string {
	out := make(map[string]map[string][]string)
	for _, a := range activities {
		if opts := workflow.ResolveActivityParamOptions(a.Arguments, sets); opts != nil {
			out[workflow.ActivityOptionKey(a.ActNamespace, a.ActName)] = opts
		}
	}
	return out
}

// nodeOptionMap 各节点参数的可选值：节点 ID -> 参数 key -> 可选值
func nodeOptionMap(nodes []*workflow.NodeDef, activities []*workflow.ActivityDef, sets map[string][]string) map[string]map[string][]string {
	options := activityOptionMap(activities, sets)
	out := make(map[string]map[string][]string)
	for _, n := range nodes {
		if opts := n.ResolveParamOptions(options); opts != nil {
			out[n.NodeID] = opts
		}
	}
	return out
}

func fillOptionSetRefs(sets []*workflow.OptionSetDef, activities []*workflow.ActivityDef) {
	refs := make(map[string][]workflow.OptionSetRef)
	for _, a := range activities {
		for param, key := range workflow.ActivityOptionRefs(a.Arguments) {
			refs[key] = append(refs[key], workflow.OptionSetRef{ActivityID: a.ActivityID, Name: a.Name, ParamKey: param})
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
