package service

import (
	"context"
	"testing"
)

// 批量删除发布版本的入参校验：空列表直接返回 0，非正数版本号拒绝（都在访问仓储之前返回）。
func TestBatchDeleteRootChainReleasesValidate(t *testing.T) {
	s := &WorkflowService{}
	if n, err := s.BatchDeleteRootChainReleases(context.Background(), "p", "R1", nil); err != nil || n != 0 {
		t.Fatalf("empty versions: n=%d err=%v, want 0 nil", n, err)
	}
	if _, err := s.BatchDeleteRootChainReleases(context.Background(), "p", "R1", []string{"2", "0"}); err == nil {
		t.Fatal("version 0 should be rejected")
	}
}
