package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/rulego/rulego/api/types"
)

// rootChainCalls 一条根链的名称和它引用的根链。
type rootChainCalls struct {
	name    string
	targets map[string]bool // 被引用的根链 ID → 是否来自线上版本（false 表示只在草稿里引用）
}

// rootChainStep 循环路径上的一条根链；published 表示它引用下一条根链的是线上版本。
type rootChainStep struct {
	chainID   string
	name      string
	published bool
}

// checkRootChainCycle 保存根链草稿前检查循环引用：从待保存的草稿出发，沿根链引用关系一直向下查找，
// 只要能找到自己就返回 ErrRootChainCycle，不判断流程执行时是否真的会走到。
// 其他根链的草稿与线上版本里的引用都算；待保存的根链只看本次提交的内容，以便去掉引用后能保存成功。
// 只看引用了根链的节点，并且只查询被引用到的根链；草稿没有引用任何根链时不查询其他根链。
func (s *WorkflowService) checkRootChainCycle(ctx context.Context, def *workflow.RootChainDef) error {
	targets, err := s.rootChainCallTargets(ctx, def.Project, def.DSLJSON)
	if err != nil {
		return err
	}
	path, err := findRootChainCycle(def.ChainID, def.Name, targets, func(ids []string) (map[string]*rootChainCalls, error) {
		return s.loadRootChainCalls(ctx, def.Project, ids)
	})
	if err != nil {
		return err
	}
	if len(path) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", workflow.ErrRootChainCycle, formatRootChainCycle(path))
}

// loadRootChainCalls 批量读取根链草稿与当前线上版本引用的根链；没有引用任何根链的不在返回结果里。
func (s *WorkflowService) loadRootChainCalls(ctx context.Context, project string, ids []string) (map[string]*rootChainCalls, error) {
	drafts, err := s.rootChainRepo.ListCallCandidates(ctx, project, ids)
	if err != nil {
		return nil, fmt.Errorf("list root chains for cycle check failed: %w", err)
	}
	releases, err := s.releaseRepo.ListCurrentCallCandidates(ctx, project, ids)
	if err != nil {
		return nil, fmt.Errorf("list root chain releases for cycle check failed: %w", err)
	}
	out := make(map[string]*rootChainCalls)
	add := func(chainID, name, dsl string, published bool) error {
		targets, err := s.rootChainCallTargets(ctx, project, dsl)
		if err != nil || len(targets) == 0 {
			return err
		}
		c := out[chainID]
		if c == nil {
			c = &rootChainCalls{name: name, targets: make(map[string]bool)}
			out[chainID] = c
		}
		for _, t := range targets {
			c.targets[t] = c.targets[t] || published
		}
		return nil
	}
	for _, d := range drafts {
		if err := add(d.ChainID, d.Name, d.DSLJSON, false); err != nil {
			return nil, err
		}
	}
	for _, r := range releases {
		if err := add(r.ChainID, r.Name, r.DSLJSON, true); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rootChainCallTargets 返回 DSL 里引用的根链 ID（去重），含子链里的引用：
// 子链内容优先取 DSL 里嵌入的，未嵌入的旧数据按子链 ID 读取当前配置；子链已不存在或内容无法解析时忽略。
func (s *WorkflowService) rootChainCallTargets(ctx context.Context, project, dslJSON string) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	visited := make(map[string]bool)
	var visit func(dsl string, embedded map[string][]byte) error
	visit = func(dsl string, embedded map[string][]byte) error {
		chain := new(types.RuleChain)
		if err := json.Unmarshal([]byte(dsl), chain); err != nil {
			return nil // 内容损坏的链无法执行，按没有引用处理，不影响本次保存
		}
		for _, n := range chain.Metadata.Nodes {
			if target, _, ok := rootChainCallTarget(n); ok && target != "" && !seen[target] {
				seen[target] = true
				out = append(out, target)
			}
		}
		for _, ft := range engine.FlowTargets(chain.Metadata.Nodes) {
			if visited[ft.TargetID] {
				continue
			}
			visited[ft.TargetID] = true
			if sub, ok := embedded[ft.TargetID]; ok {
				if err := visit(string(sub), embedded); err != nil {
					return err
				}
				continue
			}
			subs, err := s.subChainRepo.ListByIDs(ctx, project, []string{ft.SubChainID})
			if err != nil {
				return fmt.Errorf("get sub chain %s for cycle check failed: %w", ft.SubChainID, err)
			}
			for _, sc := range subs {
				more, _ := engine.ExtractEmbeddedSubChains([]byte(sc.DSLJSON))
				if err := visit(sc.DSLJSON, more); err != nil {
					return err
				}
			}
		}
		return nil
	}
	embedded, _ := engine.ExtractEmbeddedSubChains([]byte(dslJSON))
	if err := visit(dslJSON, embedded); err != nil {
		return nil, err
	}
	return out, nil
}

// findRootChainCycle 从 self 出发逐层查找回到 self 的最短引用路径，返回路径上依次经过的根链（首尾都是 self）；没有循环返回 nil。
// load 按 ID 批量读取一层根链的引用，每条根链只读一次。
func findRootChainCycle(self, selfName string, selfTargets []string, load func(ids []string) (map[string]*rootChainCalls, error)) ([]rootChainStep, error) {
	start := []rootChainStep{{chainID: self, name: selfName}}
	paths := make(map[string][]rootChainStep) // 根链 ID → 从 self 到它的上一级的路径
	var level []string
	for _, t := range selfTargets {
		if t == self {
			return append(start, start[0]), nil
		}
		if _, ok := paths[t]; !ok {
			paths[t] = start
			level = append(level, t)
		}
	}
	for len(level) > 0 {
		sort.Strings(level) // 固定顺序，同样的数据给出同样的提示
		calls, err := load(level)
		if err != nil {
			return nil, err
		}
		var next []string
		for _, id := range level {
			c := calls[id]
			if c == nil {
				continue
			}
			for t, published := range c.targets {
				if _, ok := paths[t]; ok {
					continue
				}
				path := append(append([]rootChainStep{}, paths[id]...), rootChainStep{chainID: id, name: c.name, published: published})
				if t == self {
					return append(path, start[0]), nil
				}
				paths[t] = path
				next = append(next, t)
			}
		}
		level = next
	}
	return nil, nil
}

// formatRootChainCycle 把循环路径写成提示文案，中间的根链标明引用它下一级的是线上版本还是草稿，便于找到要改的地方。
// 例：R000001「A」 → R000002「B」（草稿） → R000001「A」
func formatRootChainCycle(path []rootChainStep) string {
	parts := make([]string, 0, len(path))
	for i, p := range path {
		text := p.chainID
		if p.name != "" {
			text += "「" + p.name + "」"
		}
		if i > 0 && i+1 < len(path) {
			if p.published {
				text += "（线上版本）"
			} else {
				text += "（草稿）"
			}
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " → ")
}
