package models

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 根链、子链转定义时带上创建/更新时间；没有时间时不输出字段
func TestChainToDef_Time(t *testing.T) {
	created := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	updated := created.Add(time.Hour)

	root := (&RootChainModel{CreatedAt: created, UpdatedAt: updated}).ToDef()
	if root.CreatedAt == nil || !root.CreatedAt.Equal(created) || root.UpdatedAt == nil || !root.UpdatedAt.Equal(updated) {
		t.Fatalf("root chain time = %v, %v", root.CreatedAt, root.UpdatedAt)
	}
	sub := (&SubChainModel{CreatedAt: created, UpdatedAt: updated}).ToDef()
	if sub.CreatedAt == nil || !sub.CreatedAt.Equal(created) || sub.UpdatedAt == nil || !sub.UpdatedAt.Equal(updated) {
		t.Fatalf("sub chain time = %v, %v", sub.CreatedAt, sub.UpdatedAt)
	}

	for _, def := range []any{(&RootChainModel{}).ToDef(), (&SubChainModel{}).ToDef()} {
		b, err := json.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "created_at") || strings.Contains(string(b), "updated_at") {
			t.Fatalf("zero time should be omitted: %s", b)
		}
	}
}
