package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/store"
)

func awaitFile(t *testing.T, path string, within time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// r3 section 2: SIGTERM drains with the doors open. While a tool call runs,
// status and set reach the daemon over its socket; once the tool returns the
// daemon exits 0 at once, with the tool's own result and the set in the store.
func TestSIGTERMLeavesTheDoorsOpenUntilTheSeal(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a daemon and stops it; skipped under -short")
	}
	marks := t.TempDir()
	started, release := filepath.Join(marks, "started"), filepath.Join(marks, "release")
	job := fmt.Sprintf("touch %s; while [ ! -e %s ]; do sleep 0.05; done; echo done", started, release)
	prov := newScriptedProvider(t, func(last string) (bool, string) {
		if strings.Contains(last, "long job") {
			return false, sseBash("toolu_drain", job)
		}
		return false, sseText("ack")
	})
	rig := newSendRig(t, prov.srv.URL)
	rig.env = append(rig.env, "FIGARO_NO_SELF_SPAWN=1")

	logPath := filepath.Join(marks, "daemon.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	logs := func() string {
		b, _ := os.ReadFile(logPath)
		j, _ := os.ReadFile(filepath.Join(rig.envValue("FIGARO_STATE_DIR"), "logs.jsonl"))
		return string(b) + string(j)
	}
	daemon := exec.Command(rig.bin, "--angelus")
	daemon.Env = rig.env
	daemon.Stderr = logFile
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	waited := make(chan struct{})
	go func() { exited <- daemon.Wait(); close(waited) }()
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0o600)
		_ = daemon.Process.Kill()
		<-waited
		if t.Failed() {
			t.Logf("daemon log:\n%s", logs())
		}
	})
	deadline := time.Now().Add(20 * time.Second)
	for rig.cmd("ls").Run() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("the daemon never answered:\n%s", logs())
		}
		time.Sleep(50 * time.Millisecond)
	}

	aria := rig.mint(t, "long job")
	awaitFile(t, started, 30*time.Second, "the tool call")
	time.Sleep(500 * time.Millisecond)

	if err := daemon.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	rig.must(t, "status", "--id", aria)
	rig.must(t, "set", "--id", aria, "mantra", "drained, not dropped")
	select {
	case err := <-exited:
		t.Fatalf("the daemon exited with the tool call still running: %v", err)
	default:
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	released := time.Now()
	select {
	case err := <-exited:
		t.Logf("exited %v after the tool call was released", time.Since(released))
		if err != nil {
			t.Fatalf("the drained daemon exited with %v, want 0", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the daemon did not exit within 2s of its last tool call returning")
	}

	b, err := store.NewXwalBackend(filepath.Join(rig.envValue("FIGARO_STATE_DIR"), "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	snap, err := b.FormState(aria)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("mantra"); v == nil || *v != "drained, not dropped" {
		t.Fatalf("the set during the drain did not land: %v", v)
	}
	ir, err := b.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	var result *message.Content
	for _, e := range ir.Read() {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult && c.ToolCallID == "toolu_drain" {
				c := c
				result = &c
			}
		}
	}
	if result == nil || result.IsError || !strings.Contains(result.Text, "done") {
		t.Fatalf("the drained tool call's result is %+v, want its own output", result)
	}
}
