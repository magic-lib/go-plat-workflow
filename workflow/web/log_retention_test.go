package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckLogRetentionDays(t *testing.T) {
	n := func(v int) *int { return &v }
	for _, c := range []struct {
		name  string
		days  *int
		admin bool
		want  int
	}{
		{"不传表示不修改", nil, false, http.StatusOK},
		{"非管理员不能改", n(30), false, http.StatusForbidden},
		{"0 表示全局配置", n(0), true, http.StatusOK},
		{"小于下限", n(9), true, http.StatusBadRequest},
		{"负数", n(-1), true, http.StatusBadRequest},
		{"下限", n(10), true, http.StatusOK},
		{"超过上限", n(3651), true, http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		if ok := checkLogRetentionDays(w, c.days, c.admin); ok != (c.want == http.StatusOK) || w.Code != c.want {
			t.Errorf("%s: ok=%v code=%d, want code %d", c.name, ok, w.Code, c.want)
		}
	}
}
