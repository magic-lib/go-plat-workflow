package repo

import (
	"testing"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// TestPreferAsEffective 没有生效版本时：先取生效时间最新的；都没有生效时间的，取版本号最大的（按版本先后，不按字符串）。
func TestPreferAsEffective(t *testing.T) {
	early := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	late := early.Add(time.Hour)
	row := func(id uint, version string, at *time.Time) models.RootChainReleaseModel {
		var m models.RootChainReleaseModel
		m.ID, m.Version, m.EffectiveAt = id, version, at
		return m
	}
	cases := []struct {
		name string
		rows []models.RootChainReleaseModel
		want string
	}{
		{"生效时间最新的优先于版本号", []models.RootChainReleaseModel{row(1, "1", &late), row(2, "2", &early), row(3, "3", nil)}, "1"},
		{"都没有生效时间取最大版本", []models.RootChainReleaseModel{row(3, "9", nil), row(1, "30.10", nil), row(2, "30.2", nil)}, "30.10"},
	}
	for _, c := range cases {
		best := &c.rows[0]
		for i := range c.rows {
			if preferAsEffective(&c.rows[i], best) {
				best = &c.rows[i]
			}
		}
		if best.Version != c.want {
			t.Errorf("%s：选中 v%s，应为 v%s", c.name, best.Version, c.want)
		}
	}
}
