package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// rootChainCallEdge 一条根链引用关系：caller 引用了 target。
type rootChainCallEdge struct {
	target    string
	published bool // 引用来自 caller 的线上版本；false 表示只在草稿里引用
}

// checkRootChainCycle 保存根链草稿前检查循环引用：从待保存的草稿出发，沿根链引用关系一直向下查找，
// 只要能找到自己就返回 ErrRootChainCycle，不判断流程执行时是否真的会走到。
// 其他根链的草稿与线上版本里的引用都算；待保存的根链只看本次提交的内容，以便去掉引用后能保存成功。
func (s *WorkflowService) checkRootChainCycle(ctx context.Context, def *workflow.RootChainDef) error {
	roots, err := s.rootChainRepo.List(ctx, def.Project)
	if err != nil {
		return fmt.Errorf("list root chains for cycle check failed: %w", err)
	}
	usage, err := s.buildRootChainUsageOf(ctx, def.Project, replaceRootChain(roots, def))
	if err != nil {
		return fmt.Errorf("build root chain usage for cycle check failed: %w", err)
	}
	if !hasRootChainCaller(usage.draft, def.ChainID) {
		return nil // 没有引用任何根链，不可能循环
	}
	published, err := s.buildPublishedRefIndex(ctx, def.Project)
	if err != nil {
		return fmt.Errorf("build published ref index for cycle check failed: %w", err)
	}
	path := findRootChainCycle(def.ChainID, usage.draft, published)
	if len(path) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", workflow.ErrRootChainCycle, formatRootChainCycle(def.ChainID, path, usage.roots))
}

// replaceRootChain 返回用 def 替换同 ID 根链后的列表（不存在则追加），不修改入参。
func replaceRootChain(roots []*workflow.RootChainDef, def *workflow.RootChainDef) []*workflow.RootChainDef {
	out := make([]*workflow.RootChainDef, 0, len(roots)+1)
	for _, r := range roots {
		if r != nil && r.ChainID != def.ChainID {
			out = append(out, r)
		}
	}
	return append(out, def)
}

// hasRootChainCaller 判断 caller 在索引里是否引用了任意根链（未选择目标的调用节点不算）。
func hasRootChainCaller(idx *publishedRefIndex, caller string) bool {
	for target, callers := range idx.callChains {
		if _, ok := callers[caller]; ok && target != "" {
			return true
		}
	}
	return false
}

// findRootChainCycle 从 self 出发按广度优先查找回到 self 的最短引用路径，返回路径上的每条引用；没有循环返回 nil。
// self 的线上版本引用不参与（本次保存的草稿才是要检查的内容）。
func findRootChainCycle(self string, draft, published *publishedRefIndex) []rootChainCallEdge {
	edges := make(map[string]map[string]bool) // caller → target → 是否线上版本引用
	collect := func(idx *publishedRefIndex, isPublished bool) {
		for target, callers := range idx.callChains {
			for caller := range callers {
				if target == "" || (isPublished && caller == self) {
					continue
				}
				if edges[caller] == nil {
					edges[caller] = make(map[string]bool)
				}
				edges[caller][target] = edges[caller][target] || isPublished
			}
		}
	}
	collect(draft, false)
	collect(published, true)

	visited := make(map[string]bool)
	queue := []string{self}
	paths := map[string][]rootChainCallEdge{self: nil}
	for len(queue) > 0 {
		caller := queue[0]
		queue = queue[1:]
		targets := make([]string, 0, len(edges[caller]))
		for t := range edges[caller] {
			targets = append(targets, t)
		}
		sort.Strings(targets) // 固定遍历顺序，同样的数据给出同样的提示
		for _, t := range targets {
			if visited[t] {
				continue
			}
			visited[t] = true
			path := append(append([]rootChainCallEdge{}, paths[caller]...), rootChainCallEdge{target: t, published: edges[caller][t]})
			if t == self {
				return path
			}
			paths[t] = path
			queue = append(queue, t)
		}
	}
	return nil
}

// formatRootChainCycle 把循环路径写成提示文案，中间的根链标明引用它下一级的是线上版本还是草稿，便于找到要改的地方。
// 例：R000001「A」 → R000002「B」（草稿） → R000001「A」
func formatRootChainCycle(self string, path []rootChainCallEdge, roots map[string]*workflow.RootChainDef) string {
	label := func(id string) string {
		if r := roots[id]; r != nil && r.Name != "" {
			return id + "「" + r.Name + "」"
		}
		return id
	}
	parts := []string{label(self)}
	for i, e := range path {
		text := label(e.target)
		if i+1 < len(path) {
			if path[i+1].published {
				text += "（线上版本）"
			} else {
				text += "（草稿）"
			}
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " → ")
}
