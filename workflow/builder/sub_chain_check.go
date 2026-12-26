package builder

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/magic-lib/go-plat-utils/conv"
	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/rulego/rulego/api/types"
)

// checkSubChainNodes 子链不能调用根链（调用根链节点、循环体为根链的循环节点）：
// 根链引用子链、子链再调用根链会形成循环。有这类节点时返回 ErrSubChainCallsRootChain。
func checkSubChainNodes(nodes []*types.RuleNode) error {
	found := make([]string, 0)
	for _, n := range nodes {
		if n == nil {
			continue
		}
		switch n.Type {
		case common.RootChainCallNodeTypeName:
			found = append(found, n.Id+"（调用根链节点）")
		case common.LoopNodeTypeName:
			loop, _ := n.Configuration[common.LoopConfigField].(map[string]any)
			if strings.TrimSpace(conv.String(loop["body_type"])) == common.LoopBodyRootChain {
				found = append(found, n.Id+"（循环体为根链的循环节点）")
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("%w：%s，请移除或改用子链后再保存", workflow.ErrSubChainCallsRootChain, strings.Join(found, "、"))
}

// CheckSubChainDSL 直接保存子链 DSL 前的检查，规则同 checkSubChainNodes。DSL 为空或不是合法 JSON 时不检查。
func CheckSubChainDSL(dslJSON string) error {
	chain := &types.RuleChain{}
	if json.Unmarshal([]byte(dslJSON), chain) != nil {
		return nil
	}
	return checkSubChainNodes(chain.Metadata.Nodes)
}
