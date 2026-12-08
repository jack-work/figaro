package local

import (
	"os"
	"strings"
	"testing"
)

func TestWindowsEndsAToolTreeOnlyThroughItsJobObject(t *testing.T) {
	src, err := os.ReadFile("proc_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, by := range []string{"taskkill", "/PID", "TerminateProcess"} {
		if strings.Contains(string(src), by) {
			t.Errorf("proc_windows.go names %q: a tool tree is ended by its job handle, never by a pid the process may no longer hold", by)
		}
	}
	if !strings.Contains(string(src), "TerminateJobObject") {
		t.Error("proc_windows.go no longer ends a tree through its job object")
	}
}
