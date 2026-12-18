package builder

import (
	"errors"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/nodemock"
)

// TestPrepareNodeMockOverrides 验证保存根链时：已删除节点的 Mock 配置被裁剪、空配置去掉，
// 开启的 Mock 要校验通过，未开启的半成品原样保存。
func TestPrepareNodeMockOverrides(t *testing.T) {
	valid := map[string]bool{"N1__a": true, "N2__b": true, "N3__c": true}
	got, err := prepareNodeMockOverrides(map[string]*nodemock.Config{
		"N1__a":    {Enabled: true, Mode: nodemock.ModeJSON, JSON: `{"a":1}`},
		"N2__b":    {Enabled: false, Mode: nodemock.ModeJSON, JSON: `{bad`},
		"N3__c":    nil,
		"N9__gone": {Enabled: true, Mode: nodemock.ModeJSON, JSON: `{}`},
	}, valid)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(got) != 2 || got["N1__a"] == nil || got["N2__b"] == nil {
		t.Fatalf("got = %+v", got)
	}

	_, err = prepareNodeMockOverrides(map[string]*nodemock.Config{
		"N1__a": {Enabled: true, Mode: nodemock.ModeJSON, JSON: `{bad`},
	}, valid)
	if !errors.Is(err, workflow.ErrDSLBuildFailed) {
		t.Fatalf("开启的 Mock 配置有误时应返回 ErrDSLBuildFailed，got %v", err)
	}

	if got, err := prepareNodeMockOverrides(nil, valid); err != nil || got != nil {
		t.Fatalf("nil 配置应原样返回 nil，got %v %v", got, err)
	}
}
