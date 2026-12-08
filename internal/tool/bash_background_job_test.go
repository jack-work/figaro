package tool_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAJobStartedWithAmpersandInAForegroundCallOutlivesTheCall(t *testing.T) {
	dir := t.TempDir()
	b := newBash(t, dir)
	pidf := filepath.Join(dir, "child")
	_, err := b.Execute(context.Background(), map[string]interface{}{
		"command": fmt.Sprintf("sleep 300 >/dev/null 2>&1 & echo $! > %q; echo started", pidf),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(pidf)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	time.Sleep(300 * time.Millisecond)
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	alive := err == nil && !strings.Contains(string(stat), ") Z ")
	if !alive {
		t.Errorf("the `cmd &` child %d of a finished foreground bash call died when the call returned", pid)
	}
}
