package workflow

import (
	"errors"
	"slices"
	"testing"
)

func TestParseReleaseVersion(t *testing.T) {
	for s, want := range map[string]string{"30": "30", "30.1": "30.1", "30.10": "30.10", " v30.1.2 ": "30.1.2", "1.999.999": "1.999.999"} {
		if got, err := ParseReleaseVersion(s); err != nil || got != want {
			t.Errorf("parse %q = %q, %v, want %q", s, got, err, want)
		}
	}
	for _, s := range []string{"", "0", "30.", "30.0", "30.01", "30.1.0", "30.1.2.3", "30.1000", "a", "-1", "30.+1", "30' OR 1"} {
		if v, err := ParseReleaseVersion(s); !errors.Is(err, ErrInvalidReleaseVersion) {
			t.Errorf("parse %q = %q, %v, want ErrInvalidReleaseVersion", s, v, err)
		}
	}
}

func TestCompareReleaseVersion(t *testing.T) {
	want := []string{"", "2", "30", "30.1", "30.1.2", "30.1.10", "30.2", "30.10", "31", "100"}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortFunc(got, CompareReleaseVersion)
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestReleaseID(t *testing.T) {
	for _, s := range []string{"R000005@3", "R000005@30.10", "R000005@30.1.2"} {
		id, v, ok := ParseReleaseID(s)
		if !ok || ReleaseID(id, v) != s {
			t.Errorf("round trip %q = %q %q %v", s, id, v, ok)
		}
	}
	for _, s := range []string{"", "R000005", "@3", "R000005@", "R000005@0", "R000005@x"} {
		if _, _, ok := ParseReleaseID(s); ok {
			t.Errorf("%q should be invalid", s)
		}
	}
}

func TestNextMainReleaseVersion(t *testing.T) {
	if got := NextMainReleaseVersion(nil); got != "1" {
		t.Errorf("first = %s", got)
	}
	// 按数字比较（9 < 10），且不受子版本影响
	if got := NextMainReleaseVersion([]string{"9", "10", "10.99", "8"}); got != "11" {
		t.Errorf("next = %s, want 11", got)
	}
}

func TestSubReleaseVersion(t *testing.T) {
	used := []string{"3.8", "29.7", "30", "30.1", "30.2", "30.2.4", "31", "31.9", "32.9", "32.10"}
	for base, want := range map[string]string{"30": "30.3", "30.1": "30.1.1", "30.2": "30.2.5", "30.2.4": "30.2.5", "29": "29.8", "28": "28.1", "3": "3.9", "32": "32.11"} {
		got, err := NextSubReleaseVersion(base, used)
		if err != nil || got != want {
			t.Errorf("next(%s) = %s, %v, want %s", base, got, err, want)
		}
		if err := CheckSubReleaseVersion(base, got, used); err != nil {
			t.Errorf("default version of %s rejected: %v", base, err)
		}
	}
	if _, err := NextSubReleaseVersion("30", []string{"30.999"}); !errors.Is(err, ErrInvalidReleaseVersion) {
		t.Errorf("exhausted sub versions: %v", err)
	}
	if err := CheckSubReleaseVersion("30", "30.8", used); err != nil {
		t.Errorf("custom 30.8 rejected: %v", err)
	}
	for _, c := range [][2]string{{"30", "30"}, {"30", "31"}, {"30", "31.1"}, {"30", "30.1.1"}, {"30", "30.2"}, {"30.1", "30.3"}, {"30.1", "30.2.9"}, {"30.2.4", "30.2.4"}} {
		if err := CheckSubReleaseVersion(c[0], c[1], used); !errors.Is(err, ErrInvalidReleaseVersion) {
			t.Errorf("base %s version %s should be rejected, got %v", c[0], c[1], err)
		}
	}
}

func TestLastMainReleaseVersion(t *testing.T) {
	for _, c := range []struct {
		used []string
		want string
	}{{nil, ""}, {[]string{"9", "10", "10.3", "2"}, "10"}} {
		if got := LastMainReleaseVersion(c.used); got != c.want {
			t.Errorf("LastMainReleaseVersion(%v) = %q, want %q", c.used, got, c.want)
		}
	}
}

func TestSplitReleaseVersion(t *testing.T) {
	for v, want := range map[string]struct {
		parent string
		no     int
	}{"31": {"", 31}, "20.3": {"20", 3}, "20.3.1": {"20.3", 1}} {
		if parent, no, err := SplitReleaseVersion(v); err != nil || parent != want.parent || no != want.no {
			t.Errorf("SplitReleaseVersion(%s) = %q, %d, %v", v, parent, no, err)
		}
	}
	if _, _, err := SplitReleaseVersion("20.x"); err == nil {
		t.Error("格式不对应返回错误")
	}
}
