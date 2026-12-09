//go:build linux

package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/testfence"
	"github.com/jack-work/figaro/internal/testreap"
)

// drainRig runs a daemon the way the home-manager unit does, as a transient
// socket and service pair in the user's own manager, on a store and runtime
// dir of its own. The service's ExecStart is a link, so pointing the link at
// another build is what a switch does to the live unit.
type drainRig struct {
	t      *testing.T
	root   string
	unit   string
	link   string
	oldExe string
	newExe string
	env    []string
}

func userManagerOrSkip(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("runs transient units in the user's systemd; skipped under -short")
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("no systemd-run")
	}
	if err := exec.Command("systemctl", "--user", "show-environment").Run(); err != nil {
		t.Skipf("no user manager to run transient units in: %v", err)
	}
}

func buildFigaroAs(t *testing.T, out, semver string) {
	t.Helper()
	rev, _ := exec.Command("git", "rev-parse", "--short=12", "HEAD").Output()
	ld := fmt.Sprintf("-X github.com/jack-work/figaro/internal/boot.commit=%s -X github.com/jack-work/figaro/internal/boot.semver=%s",
		strings.TrimSpace(string(rev)), semver)
	cmd := exec.Command("go", "build", "-ldflags", ld, "-o", out, "./cmd/figaro")
	cmd.Dir = repoRoot(t)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
}

func newDrainRig(t *testing.T, providerURL string) *drainRig {
	t.Helper()
	userManagerOrSkip(t)
	scope := testreap.Scope(t)
	root, err := os.MkdirTemp("/var/tmp", "figaro-su-l5-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	for _, sub := range []string{"run", "state", "cache", "config/outfits", "hush", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, body string) {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("config/config.toml", "default_outfit = \"default\"\n")
	write("config/outfits/default.toml", "[system]\nprovider = \"anthropic\"\nmodel = \"claude-sonnet-4-5\"\n")

	nonce := make([]byte, 4)
	_, _ = rand.Read(nonce)
	r := &drainRig{
		t:      t,
		root:   root,
		unit:   "figaro-su-l5-" + hex.EncodeToString(nonce),
		link:   filepath.Join(root, "bin", "figaro"),
		oldExe: filepath.Join(root, "bin", "figaro-0.102.1"),
		newExe: filepath.Join(root, "bin", "figaro-0.102.2"),
	}
	buildFigaroAs(t, r.oldExe, "0.102.1")
	buildFigaroAs(t, r.newExe, "0.102.2")
	r.point(r.oldExe)

	daemonEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"FIGARO_RUNTIME_DIR=" + filepath.Join(root, "run"),
		"FIGARO_STATE_DIR=" + filepath.Join(root, "state"),
		"FIGARO_CACHE_DIR=" + filepath.Join(root, "cache"),
		"FIGARO_CONFIG_DIR=" + filepath.Join(root, "config"),
		"FIGARO_HUSH_APP=figaro-test-su-l5",
		"FIGARO_HUSH_DIR=" + filepath.Join(root, "hush"),
		"FIGARO_HUSH_PASSPHRASE=figaro-su-l5-e2e",
		"FIGARO_HUSH_TTL=2m",
		"FIGARO_NO_BIND=1",
		"FIGARO_NO_SELF_SPAWN=1",
		"FIGARO_SYSTEMD_UNIT=" + r.unit + ".service",
		"HUSH_NO_AGENT_SCOPE=1",
		"FIGARO_NO_ANGELUS_SCOPE=1",
		"FIGARO_NO_BROWSER=1",
		"BROWSER=" + testfence.NoBrowser,
		"DBUS_SESSION_BUS_ADDRESS=" + testfence.DeadSessionBus,
		"ANTHROPIC_API_KEY=sk-ant-held",
		"ANTHROPIC_BASE_URL=" + providerURL,
		scope,
	}
	r.env = append(hostEnvWithoutKnobs(), daemonEnv[1:]...)

	args := []string{"--user", "--quiet", "--unit=" + r.unit,
		"--socket-property=ListenStream=" + filepath.Join(root, "run", "angelus.sock"),
		"--socket-property=FileDescriptorName=angelus",
		"--socket-property=SocketMode=0600",
		"-p", "Type=exec", "-p", "KillMode=mixed", "-p", "Delegate=yes",
		"-p", "Restart=on-failure", "-p", "TimeoutStopSec=80",
	}
	set := map[string]bool{}
	for _, kv := range daemonEnv {
		k, _, _ := strings.Cut(kv, "=")
		set[k] = true
		args = append(args, "-E", kv)
	}
	if out, err := exec.Command("systemctl", "--user", "show-environment").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if k, _, ok := strings.Cut(line, "="); ok && figaroKnob(k) && !set[k] {
				args = append(args, "-p", "UnsetEnvironment="+k)
			}
		}
	}
	args = append(args, "--", r.link, "--angelus")
	if out, err := exec.Command("systemd-run", args...).CombinedOutput(); err != nil {
		t.Fatalf("systemd-run: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("journalctl", "--user", "--no-pager", "-n", "200", "-u", r.unit+".service", "-u", r.unit+"-upgrade.service").CombinedOutput()
			t.Logf("journal:\n%s", out)
		}
		_ = exec.Command("systemctl", "--user", "stop", r.unit+"-upgrade.service", r.unit+".socket", r.unit+".service").Run()
		_ = exec.Command("systemctl", "--user", "reset-failed", r.unit+"-upgrade.service", r.unit+".socket", r.unit+".service").Run()
	})
	return r
}

func (r *drainRig) point(exe string) {
	r.t.Helper()
	tmp := r.link + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(exe, tmp); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(tmp, r.link); err != nil {
		r.t.Fatal(err)
	}
}

func (r *drainRig) cmd(args ...string) *exec.Cmd {
	return (&sendRig{t: r.t, bin: r.link, env: r.env}).cmd(args...)
}

func (r *drainRig) must(args ...string) string {
	r.t.Helper()
	out, err := r.cmd(args...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("figaro %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (r *drainRig) show() daemonUnit {
	r.t.Helper()
	u := showDaemonUnit(r.unit+".service", "user")
	if u == nil {
		r.t.Fatalf("%s.service is not loaded", r.unit)
	}
	return *u
}

func (r *drainRig) await(within time.Duration, what string, ok func(daemonUnit) bool) daemonUnit {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		u := r.show()
		if ok(u) {
			return u
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s never happened: %s is %s/%s, pid %d", what, u.Name, u.Active, u.Sub, u.MainPID)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (r *drainRig) mint(prompt string) string {
	r.t.Helper()
	sr := &sendRig{t: r.t, bin: r.link, env: r.env}
	return sr.mint(r.t, prompt)
}

func (r *drainRig) noTmux() string {
	return "figaro-su-l5-none-" + strconv.Itoa(os.Getpid())
}

// r1 L5: under a unit, upgrade --drain restarts at once, through the unit,
// with a tool call still running. The old daemon drains: it is stopping
// while the call runs, keeps the call's own result, and the turn resumes on
// the new build the link now names.
func TestUpgradeDrainRestartsTheUnitWithAToolCallRunning(t *testing.T) {
	marks := t.TempDir()
	started, release := filepath.Join(marks, "started"), filepath.Join(marks, "release")
	job := fmt.Sprintf("touch %s; while [ ! -e %s ]; do sleep 0.05; done; echo done-%s", started, release, "draining")
	prov := newScriptedProvider(t, func(last string) (bool, string) {
		switch {
		case strings.Contains(last, "done-draining"):
			return false, sseText("resumed")
		case strings.Contains(last, "long job"):
			return false, sseBash("toolu_drain", job)
		}
		return false, sseText("ack")
	})
	r := newDrainRig(t, prov.srv.URL)
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })

	r.must("ls")
	before := r.await(30*time.Second, "the first start", func(u daemonUnit) bool { return u.Active == "active" && u.MainPID > 0 })
	if exe := procExe(before.MainPID); !sameExecutable(exe, r.oldExe) {
		t.Fatalf("the unit runs %s, want the old build", exe)
	}

	aria := r.mint("long job")
	awaitFile(t, started, 30*time.Second, "the tool call")
	r.point(r.newExe)

	up := r.cmd("upgrade", "--drain", "--to", r.link, "--tmux-socket", r.noTmux())
	outPath := filepath.Join(marks, "upgrade.out")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()
	up.Stdout, up.Stderr = outFile, outFile
	upgradeOut := func() string { b, _ := os.ReadFile(outPath); return string(b) }
	if err := up.Start(); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	waited := make(chan struct{})
	go func() { finished <- up.Wait(); close(waited) }()
	t.Cleanup(func() {
		_ = up.Process.Kill()
		<-waited
	})

	r.await(20*time.Second, "the drain, with the tool call still running", func(u daemonUnit) bool {
		return u.Active == "deactivating" && u.MainPID == before.MainPID
	})
	r.must("status", "--id", aria)
	n := prov.count()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("upgrade --drain: %v\n%s", err, upgradeOut())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("upgrade --drain did not return within 60s of the tool call ending:\n%s", upgradeOut())
	}
	if !strings.Contains(upgradeOut(), "figaro 0.102.2 is running") {
		t.Fatalf("upgrade --drain did not confirm the new build:\n%s", upgradeOut())
	}
	after := r.show()
	if after.MainPID == before.MainPID || !sameExecutable(procExe(after.MainPID), r.newExe) {
		t.Fatalf("pid %d (%s) serves, want a new pid on %s", after.MainPID, procExe(after.MainPID), r.newExe)
	}
	prov.awaitAsk(t, n, 30*time.Second, "done-draining")
}

func (r *drainRig) bindNull() string {
	r.t.Helper()
	out := r.must("bind", "null", "-O", "default", "-j")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var born struct {
		FigaroID string `json:"figaro_id"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &born); err != nil || born.FigaroID == "" {
		r.t.Fatalf("bind null -j printed no id: %q", out)
	}
	return born.FigaroID
}

func (r *drainRig) awaitUpgradeDone(release string, within time.Duration) {
	r.t.Helper()
	want := ": figaro " + release + " is running"
	deadline := time.Now().Add(within)
	for {
		out, _ := exec.Command("journalctl", "--user", "--no-pager", "-o", "short", "-u", r.unit+"-upgrade.service").CombinedOutput()
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasSuffix(strings.TrimSpace(line), want) {
				return
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the detached upgrade never reported the new build running:\n%s", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r *drainRig) toolResult(aria, callID string) string {
	r.t.Helper()
	_ = exec.Command("systemctl", "--user", "stop", r.unit+".socket", r.unit+".service").Run()
	b, err := store.NewXwalBackend(filepath.Join(r.root, "state", "arias"), 0)
	if err != nil {
		r.t.Fatal(err)
	}
	defer b.Close()
	ir, err := b.OpenFigIR(aria)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range ir.Read() {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult && c.ToolCallID == callID {
				return c.Text
			}
		}
	}
	return ""
}

// r1 L5: an aria upgrades its own angelus from a tool call. The call cannot
// wait for the restart, since the drain waits for the call: it hands the
// restart to a transient unit and returns "restart queued". The angelus then
// restarts on the build the link names, and the aria, watched from a tmux
// pane, resumes there.
func TestAnAriaUpgradesItsOwnAngelusFromAToolCall(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	var r *drainRig
	tmuxName := "figaro-su-l5-" + strconv.Itoa(os.Getpid())
	prov := newScriptedProvider(t, func(last string) (bool, string) {
		switch {
		case strings.Contains(last, figaro.ResumeNotice):
			return false, sseText("back on the new build")
		case strings.Contains(last, "restart queued"):
			return true, ""
		case strings.Contains(last, "upgrade yourself"):
			return false, sseBash("toolu_up", r.link+" upgrade --drain --to "+r.link+" --tmux-socket "+tmuxName)
		}
		return false, sseText("ack")
	})
	r = newDrainRig(t, prov.srv.URL)

	r.must("ls")
	before := r.await(30*time.Second, "the first start", func(u daemonUnit) bool { return u.Active == "active" && u.MainPID > 0 })
	aria := r.bindNull()

	tmux := func(args ...string) string {
		t.Helper()
		c := exec.Command("tmux", append([]string{"-L", tmuxName, "-f", "/dev/null"}, args...)...)
		c.Env = append(append([]string(nil), r.env...), "TERM=xterm-256color", "TMUX=")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	tmux("new-session", "-d", "-s", "l5", "-x", "160", "-y", "50", r.link, "listen", aria)
	t.Cleanup(func() {
		c := exec.Command("tmux", "-L", tmuxName, "kill-server")
		c.Env = append(append([]string(nil), r.env...), "TMUX=")
		_ = c.Run()
	})
	screen := func() string { return tmux("capture-pane", "-p", "-J", "-t", "l5", "-S", "-200") }

	orphan := filepath.Join(r.root, "state", "switched-to")
	if err := os.WriteFile(orphan, []byte("/nix/store/old-figaro/bin/figaro\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.point(r.newExe)
	sent := time.Now()
	r.must("send", "-f", "--id", aria, "--", "upgrade yourself")

	after := r.await(30*time.Second, "the restart on the new build", func(u daemonUnit) bool {
		return u.Active == "active" && u.MainPID > 0 && u.MainPID != before.MainPID
	})
	t.Logf("restarted %v after the prompt", time.Since(sent).Round(10*time.Millisecond))
	if exe := procExe(after.MainPID); !sameExecutable(exe, r.newExe) {
		t.Fatalf("pid %d runs %s, want %s", after.MainPID, exe, r.newExe)
	}
	prov.awaitAsk(t, 0, 30*time.Second, figaro.ResumeNotice)

	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(screen(), "back on the new build") {
		if time.Now().After(deadline) {
			t.Fatalf("the pane never showed the resumed turn:\n%s", screen())
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.awaitUpgradeDone("0.102.2", 30*time.Second)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("the upgrade left the unread %s behind: %v", orphan, err)
	}

	result := r.toolResult(aria, "toolu_up")
	if !strings.Contains(result, "restart queued") {
		t.Fatalf("the tool call's own result is %q, want restart queued", result)
	}
}
