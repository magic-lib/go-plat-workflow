package service

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/rulego/rulego/api/types"
)

// rootChainUsage 列表「Root 引用」列所需数据：根链草稿引用索引、根链当前信息与每条根链当前生效的版本号。
type rootChainUsage struct {
	// draft 根链草稿 DSL（含子链嵌套传递引用）里的引用，结构同已发布引用索引
	draft *publishedRefIndex
	// roots 根链 ChainID → 根链定义（取当前名称）
	roots map[string]*workflow.RootChainDef
	// effective 根链 ChainID → 当前生效的版本号，没有生效版本的不在其中
	effective map[string]string
}

// buildRootChainUsage 构建项目下的根链草稿引用索引，并查出根链当前信息和当前生效的版本号。
func (s *WorkflowService) buildRootChainUsage(ctx context.Context, project string) (*rootChainUsage, error) {
	roots, err := s.rootChainRepo.List(ctx, project)
	if err != nil {
		return nil, err
	}
	return s.buildRootChainUsageOf(ctx, project, roots)
}

// buildRootChainUsageOf 同 buildRootChainUsage，根链列表由调用方传入（已查过时避免重复查询）。
func (s *WorkflowService) buildRootChainUsageOf(ctx context.Context, project string, roots []*workflow.RootChainDef) (*rootChainUsage, error) {
	subs, err := s.subChainRepo.List(ctx, project, false)
	if err != nil {
		return nil, err
	}
	effective, err := s.releaseRepo.EffectiveVersionMap(ctx, project)
	if err != nil {
		return nil, err
	}
	subByID := make(map[string]*workflow.SubChainDef, len(subs))
	for _, sc := range subs {
		if sc != nil && sc.ChainID != "" {
			subByID[sc.ChainID] = sc
		}
	}
	u := &rootChainUsage{draft: newRefIndex(), roots: make(map[string]*workflow.RootChainDef, len(roots)), effective: effective}
	for _, root := range roots {
		if root == nil || root.ChainID == "" {
			continue
		}
		u.roots[root.ChainID] = root
		cur := &workflow.PublishedRootChainRef{ChainID: root.ChainID, Name: root.Name}
		indexDraftChainRefs(u.draft, root.DSLJSON, root.NodeIDs, root.SubChainIDs, subByID, cur)
	}
	return u, nil
}

// indexDraftChainRefs 把一条根链草稿 DSL 里引用的节点、activity、子链以及调用的根链记入 idx（归属根链 cur），并递归子链：
// 子链内容优先取 DSL 里嵌入的，未嵌入的取当前子链配置；DSL 解析失败时回退溯源字段 node_ids / sub_chain_ids。
func indexDraftChainRefs(idx *publishedRefIndex, dslJSON, nodeIDsCSV, subChainIDsCSV string, subByID map[string]*workflow.SubChainDef, cur *workflow.PublishedRootChainRef) {
	visited := make(map[string]bool)
	var visit func(dsl, nodeIDs, subIDs string, embedded map[string][]byte)
	visitLive := func(sid string) {
		if sid == "" || visited[sid] {
			return
		}
		visited[sid] = true
		addRef(idx.subChainChains, sid, cur)
		if sc := subByID[sid]; sc != nil {
			more, _ := engine.ExtractEmbeddedSubChains([]byte(sc.DSLJSON))
			visit(sc.DSLJSON, sc.NodeIDs, sc.SubChainIDs, more)
		}
	}
	visit = func(dsl, nodeIDs, subIDs string, embedded map[string][]byte) {
		nodes, activities, _, ok := parseReleasedDSL(dsl)
		if !ok {
			for _, id := range splitCSV(nodeIDs) {
				addRef(idx.nodeChains, baseNodeID(id), cur)
			}
			for _, raw := range splitCSV(subIDs) {
				visitLive(baseNodeID(raw))
			}
			return
		}
		for id := range nodes {
			addRef(idx.nodeChains, id, cur)
		}
		for k := range activities {
			addRef(idx.activityChains, k, cur)
		}
		chain := new(types.RuleChain)
		if err := json.Unmarshal([]byte(dsl), chain); err != nil {
			return
		}
		idx.addRootChainCalls(chain.Metadata.Nodes, cur)
		for _, ft := range engine.FlowTargets(chain.Metadata.Nodes) {
			sub, isEmbedded := embedded[ft.TargetID]
			if !isEmbedded {
				visitLive(ft.SubChainID)
				continue
			}
			if visited[ft.TargetID] {
				continue
			}
			visited[ft.TargetID] = true
			addRef(idx.subChainChains, ft.SubChainID, cur)
			visit(string(sub), "", "", embedded)
		}
	}
	embedded, _ := engine.ExtractEmbeddedSubChains([]byte(dslJSON))
	visit(dslJSON, nodeIDsCSV, subChainIDsCSV, embedded)
}

// merge 合并已发布引用与草稿引用：当前生效版本引用了的标为已发布，其余只在草稿里引用的标为草稿。
// 名称优先取根链当前名称（取不到用发布快照名称），版本号取根链当前生效的版本号；结果按根链 ID 排序。
func (u *rootChainUsage) merge(published []*workflow.PublishedRootChainRef, draft map[string]*workflow.PublishedRootChainRef) []*workflow.RootChainUsageRef {
	byID := make(map[string]*workflow.RootChainUsageRef, len(published)+len(draft))
	build := func(ref *workflow.PublishedRootChainRef, isPublished bool) *workflow.RootChainUsageRef {
		name := ref.Name
		if r := u.roots[ref.ChainID]; r != nil && r.Name != "" {
			name = r.Name
		}
		version := u.effective[ref.ChainID]
		if version == "" && isPublished {
			version = ref.Version
		}
		return &workflow.RootChainUsageRef{ChainID: ref.ChainID, Name: name, Published: isPublished, EffectiveVersion: version}
	}
	for _, p := range published {
		if p != nil && p.ChainID != "" {
			byID[p.ChainID] = build(p, true)
		}
	}
	for chainID, d := range draft {
		if _, ok := byID[chainID]; ok || d == nil {
			continue
		}
		byID[chainID] = build(d, false)
	}
	if len(byID) == 0 {
		return nil
	}
	out := make([]*workflow.RootChainUsageRef, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChainID < out[j].ChainID })
	return out
}
