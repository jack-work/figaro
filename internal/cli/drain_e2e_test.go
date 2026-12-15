package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/sdk"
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

func sseLongBash(id, command string) string {
	raw, _ := json.Marshal(map[string]any{"command": command, "yieldMs": 600000})
	partial, _ := json.Marshal(string(raw))
	empty, _ := json.Marshal(map[string]string{"command": ""})
	plain, _ := json.Marshal(string(empty))
	return strings.Replace(sseBash(id, ""), `"partial_json":`+string(plain), `"partial_json":`+string(partial), 1)
}

type stopRig struct {
	*sendRig
	daemon  *exec.Cmd
	exited  chan error
	started string
	release string
	logs    func() string
}

func newStopRig(t *testing.T) *stopRig {
	t.Helper()
	if testing.Short() {
		t.Skip("spawns a daemon and stops it; skipped under -short")
	}
	marks := t.TempDir()
	started, release := filepath.Join(marks, "started"), filepath.Join(marks, "release")
	job := fmt.Sprintf("touch %s; while [ ! -e %s ]; do sleep 0.05; done; echo done", started, release)
	prov := newScriptedProvider(t, func(last string) (bool, string) {
		if strings.Contains(last, "long job") {
			return false, sseLongBash("toolu_drain", job)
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
	t.Cleanup(func() { logFile.Close() })
	logs := func() string {
		b, _ := os.ReadFile(logPath)
		j, _ := os.ReadFile(filepath.Join(rig.envValue("FIGARO_STATE_DIR"), "logs.jsonl"))
		return string(b) + string(j)
	}
	daemon := limitedCommand(t, rig.bin, "--angelus")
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
	return &stopRig{sendRig: rig, daemon: daemon, exited: exited, started: started, release: release, logs: logs}
}

func (r *stopRig) runLongJob(t *testing.T) string {
	t.Helper()
	aria := r.mint(t, "long job")
	awaitFile(t, r.started, 30*time.Second, "the tool call")
	time.Sleep(500 * time.Millisecond)
	return aria
}

func (r *stopRig) sigterm(t *testing.T) {
	t.Helper()
	if err := r.daemon.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

func (r *stopRig) stillRunning(t *testing.T, what string) {
	t.Helper()
	select {
	case err := <-r.exited:
		t.Fatalf("the daemon exited %s: %v", what, err)
	default:
	}
}

func (r *stopRig) exitsWithin(t *testing.T, d time.Duration, what string) {
	t.Helper()
	from := time.Now()
	select {
	case err := <-r.exited:
		t.Logf("exited %v after %s", time.Since(from), what)
		if err != nil {
			t.Fatalf("the daemon exited with %v, want 0", err)
		}
	case <-time.After(d):
		t.Fatalf("the daemon did not exit within %s of %s", d, what)
	}
}

func (r *stopRig) toolResult(t *testing.T, aria string) *message.Content {
	t.Helper()
	b, err := store.NewXwalBackend(filepath.Join(r.envValue("FIGARO_STATE_DIR"), "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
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
	return result
}

// r3 section 2: SIGTERM drains with the endpoints open. While a tool call runs,
// status and set reach the daemon over its socket, for longer than any
// stage of the stop is allowed alone; once the tool returns the daemon exits
// 0 at once, with the tool's own result and the set in the store.
func TestSIGTERMLeavesTheEndpointsOpenUntilTheSeal(t *testing.T) {
	r := newStopRig(t)
	aria := r.runLongJob(t)

	r.sigterm(t)
	signalled := time.Now()
	time.Sleep(300 * time.Millisecond)
	r.must(t, "status", "--id", aria)
	r.must(t, "set", "--id", aria, "mantra", "drained, not dropped")
	time.Sleep(time.Until(signalled.Add(6 * time.Second)))
	r.stillRunning(t, "with the tool call still running")
	r.must(t, "status", "--id", aria)

	if err := os.WriteFile(r.release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.exitsWithin(t, 2*time.Second, "its last tool call returning")

	b, err := store.NewXwalBackend(filepath.Join(r.envValue("FIGARO_STATE_DIR"), "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := b.FormState(aria)
	b.Close()
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("mantra"); v == nil || *v != "drained, not dropped" {
		t.Fatalf("the set during the drain did not land: %v", v)
	}
	if result := r.toolResult(t, aria); result == nil || result.IsError || !strings.Contains(result.Text, "done") {
		t.Fatalf("the drained tool call's result is %+v, want its own output", result)
	}
}

// Carry 1: a second SIGTERM cuts the drain. The tool call that would have
// held the stop for its whole minute is interrupted and the daemon exits.
func TestASecondSIGTERMCutsTheDrain(t *testing.T) {
	r := newStopRig(t)
	aria := r.runLongJob(t)

	r.sigterm(t)
	time.Sleep(time.Second)
	r.stillRunning(t, "on the first SIGTERM with the tool call still running")
	r.sigterm(t)
	r.exitsWithin(t, 20*time.Second, "the second SIGTERM")
	if result := r.toolResult(t, aria); result != nil && !result.IsError && strings.Contains(result.Text, "done") {
		t.Fatalf("the cut tool call ran to the end: %+v", result)
	}
}

// Carry 1: the angelus stopping itself (stop --hup's halt_and_stop) is the
// same stop as a SIGTERM: it goes through the drain and exits 0, with no
// signal from anyone.
func TestHaltAndStopStopsThroughTheDrain(t *testing.T) {
	r := newStopRig(t)
	cli, err := sdk.DialAngelus(transport.UnixEndpoint(filepath.Join(r.envValue("FIGARO_RUNTIME_DIR"), "angelus.sock")))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	_, err = cli.HaltAndStop(ctx)
	cancel()
	cli.Close()
	if err != nil {
		t.Fatal(err)
	}
	r.exitsWithin(t, 15*time.Second, "halt_and_stop")
	if !strings.Contains(r.logs(), "angelus asked to stop, draining figaros") {
		t.Fatal("the self-stop did not go through the drain")
	}
}
