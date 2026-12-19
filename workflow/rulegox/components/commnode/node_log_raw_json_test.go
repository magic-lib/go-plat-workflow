package commnode

import "testing"

func TestNodeLogRawJSON(t *testing.T) {
	var nilMap map[string]any
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, ""},
		{"nil map", nilMap, ""},
		{"map", map[string]any{"a": 1}, `{"a":1}`},
		{"plain string", "abc", `"abc"`},
	}
	for _, c := range cases {
		if got := string(nodeLogRawJSON(c.in)); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
