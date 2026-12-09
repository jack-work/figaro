//go:build linux

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type smokeLog struct {
	ID     string `json:"aria_id"`
	Handle string `json:"handle"`
}

func smokeRun(t *testing.T, env []string, bin string, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(env, "FIGARO_NO_BIND=1")
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("figaro %v: %v\n%s", args, err, stderr.String())
	}
	return string(out)
}

func smokeNewLog(t *testing.T, env []string, bin, first string) smokeLog {
	t.Helper()
	var l smokeLog
	out := smokeRun(t, env, bin, "", "new", "--log", "-j", "--", first)
	if err := json.Unmarshal([]byte(out), &l); err != nil || l.ID == "" {
		t.Fatalf("new --log: %q (%v)", out, err)
	}
	return l
}

func (p *pane) waitFor(d time.Duration, ok func(string) bool) string {
	p.t.Helper()
	deadline := time.Now().Add(d)
	vis := p.visible()
	for !ok(vis) && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		vis = p.visible()
	}
	return vis
}

func lastRow(vis string) string {
	lines := strings.Split(strings.TrimRight(vis, "\n "), "\n")
	return lines[len(lines)-1]
}

// From one aria's transcript, a cited <id>:<turn> under the visual cursor
// attends that aria and lands at that turn, not at its tail. Built on aria
// logs on a sealed store, so no provider is spent and the live daemon is
// never touched.
func TestSmoke_AriaTurnRefLandsThere(t *testing.T) {
	smokeEnabled(t)
	smokeCase(t)
	r := newRestartRig(t)
	env, bin := r.env, r.bin

	b := smokeNewLog(t, env, bin, "BODY-1")
	for i := 2; i <= 12; i++ {
		smokeRun(t, env, bin, fmt.Sprintf("BODY-%d\n%s", i, strings.Repeat("filler line of the entry\n", 8)), "send", "--id", b.ID, "--stdin", "-j")
	}
	c := smokeNewLog(t, env, bin, "C one")
	smokeRun(t, env, bin, "", "kill", c.ID)
	a := smokeNewLog(t, env, bin, fmt.Sprintf("intro\n\n%s:3\n\nfile.go:12\n\n10:30", b.ID))
	smokeRun(t, env, bin, fmt.Sprintf("BARE %s\n\nREAPED %s:1\n\nUNKNOWN %s:2\n\nPAST %s:99",
		c.ID, c.ID, strings.Repeat("5a", 16), b.ID), "send", "--id", a.ID, "--stdin", "-j")
	for i := 3; i <= 8; i++ {
		var body strings.Builder
		for j := 1; j <= 8; j++ {
			fmt.Fprintf(&body, "paragraph %d of turn %d\n\n", j, i)
		}
		smokeRun(t, env, bin, body.String(), "send", "--id", a.ID, "--stdin", "-j")
	}
	smokeRun(t, env, bin, fmt.Sprintf("SELF %s:1", a.ID), "send", "--id", a.ID, "--stdin", "-j")
	smokeRun(t, env, bin, "", "set", "--id", a.ID, "ref", " "+b.ID+":5 ")

	p := newPane(t, env, bin, 100, 30)
	p.send(bin + " attend " + a.ID + " && " + bin + " listen")
	p.key("Enter")
	vis := p.waitFor(30*time.Second, func(s string) bool { return strings.Contains(s, "SELF") })
	if !strings.Contains(vis, "SELF") {
		t.Fatalf("A's transcript never painted:\n%s", vis)
	}

	hit := func(needle string) {
		p.key("Escape")
		p.send("v")
		p.send("/" + needle)
		p.key("Enter")
		time.Sleep(300 * time.Millisecond)
		p.send("a")
	}
	onB := func(s string) bool { return strings.Contains(lastRow(s), b.Handle) }

	hit(b.ID + ":3")
	vis = p.waitFor(15*time.Second, func(s string) bool { return onB(s) && strings.Contains(s, "BODY-3") })
	shot := os.Getenv("FIGARO_SMOKE_CAPTURE")
	if shot != "" {
		_ = os.WriteFile(shot, []byte(vis), 0o600)
	}
	if !onB(vis) || !strings.Contains(vis, "BODY-3") || strings.Contains(vis, "BODY-12") {
		t.Fatalf("a on %s:3 did not land on B at turn 3:\n%s", b.Handle, vis)
	}

	back := func() {
		p.key("Escape")
		p.send(":attend " + a.ID)
		p.key("Enter")
		p.waitFor(15*time.Second, func(s string) bool { return strings.Contains(lastRow(s), a.Handle) })
		p.waitIdle(5 * time.Second)
	}
	back()

	hit(c.ID)
	vis = p.waitFor(10*time.Second, func(s string) bool { return strings.Contains(s, "was reaped") })
	if !strings.Contains(vis, "was reaped") || !strings.Contains(lastRow(vis), a.Handle) {
		t.Errorf("a bare reaped id attended or said nothing:\n%s", vis)
	}

	hit(c.ID + ":1")
	vis = p.waitFor(10*time.Second, func(s string) bool { return strings.Contains(s, "was reaped") })
	if !strings.Contains(vis, "was reaped") || !strings.Contains(lastRow(vis), a.Handle) {
		t.Errorf("a reaped ref attended or said nothing:\n%s", vis)
	}

	unknown := strings.Repeat("5a", 16) + ":2"
	hit(unknown)
	vis = p.waitFor(10*time.Second, func(s string) bool { return strings.Contains(s, unknown+" is not an") })
	if !strings.Contains(vis, unknown+" is not an") || !strings.Contains(lastRow(vis), a.Handle) {
		t.Errorf("an unknown id did not fall back to a path open:\n%s", vis)
	}

	hit(a.ID + ":1")
	vis = p.waitFor(10*time.Second, func(s string) bool { return strings.Contains(s, "already showing") && strings.Contains(s, "intro") })
	if !strings.Contains(lastRow(vis), a.Handle) || !strings.Contains(vis, "intro") || strings.Contains(vis, "SELF") {
		t.Errorf("a ref to the aria on screen did not jump in place to turn 1:\n%s", vis)
	}

	hit(b.ID + ":99")
	vis = p.waitFor(15*time.Second, func(s string) bool { return onB(s) && strings.Contains(s, "99") })
	if !onB(vis) || !strings.Contains(lastRow(vis), "99") {
		t.Errorf("a turn past B's end was not said:\n%s", vis)
	}

	back()
	p.key("Escape")
	p.send(":form show")
	p.key("Enter")
	p.waitFor(10*time.Second, func(s string) bool { return strings.Contains(s, "ref:") })
	for _, k := range []string{"j", "j", "j"} {
		p.send(k)
	}
	p.key("Enter")
	vis = p.waitFor(15*time.Second, func(s string) bool { return onB(s) && strings.Contains(s, "BODY-5") })
	if !onB(vis) || !strings.Contains(vis, "BODY-5") || strings.Contains(vis, "BODY-12") {
		t.Errorf("Enter on the form value %s:5 did not land on B at turn 5:\n%s", b.Handle, vis)
	}
}
