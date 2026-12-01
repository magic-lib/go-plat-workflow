package service

import (
	"bytes"
	"strings"
	"testing"
)

func TestGenBootstrapPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		pwd, err := genBootstrapPassword(bootstrapPasswordLen)
		if err != nil {
			t.Fatalf("genBootstrapPassword: %v", err)
		}
		if len(pwd) != bootstrapPasswordLen {
			t.Fatalf("len = %d, want %d", len(pwd), bootstrapPasswordLen)
		}
		for _, c := range pwd {
			if !strings.ContainsRune(bootstrapPasswordChars, c) {
				t.Fatalf("unexpected char %q in %q", c, pwd)
			}
		}
		if seen[pwd] {
			t.Fatalf("duplicated password %q", pwd)
		}
		seen[pwd] = true
	}
}

func TestPrintBootstrapAdmin(t *testing.T) {
	var buf bytes.Buffer
	printBootstrapAdmin(&buf, "admin", "Abc123xyz")
	out := buf.String()
	for _, want := range []string{"用户名: admin", "密  码: Abc123xyz"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}
