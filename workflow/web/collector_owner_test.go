package web

import "testing"

func TestFormatCollectorOwnerID(t *testing.T) {
	if got := formatCollectorOwnerID("mysql-01", 3306, "workflow", "3f2a9c1e-1234-11ee-9b1f-0242ac120002"); got != "mysql-01:3306/workflow#3f2a9c1e" {
		t.Fatalf("got %q", got)
	}
	if got := formatCollectorOwnerID("h", 3306, "wf", "abc"); got != "h:3306/wf#abc" {
		t.Fatalf("got %q", got)
	}
}
