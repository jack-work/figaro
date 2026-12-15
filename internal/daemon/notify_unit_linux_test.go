//go:build linux

package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type transient struct {
	t    *testing.T
	unit string
}

func transientUnit(t *testing.T, kind string, props ...string) (transient, time.Duration, error) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts transient user units")
	}
	if err := exec.Command("systemctl", "--user", "show", "-p", "Version").Run(); err != nil {
		t.Skipf("no user service manager: %v", err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	u := transient{t: t, unit: fmt.Sprintf("figaro-su-l1-%s-%d.service", kind, os.Getpid())}
	t.Cleanup(func() {
		_ = exec.Command("systemctl", "--user", "stop", u.unit).Run()
		_ = exec.Command("systemctl", "--user", "reset-failed", u.unit).Run()
	})
	args := []string{"--user", "--quiet", "--unit=" + u.unit, "-p", "Type=notify", "--setenv=" + fixtureEnv + "=" + kind}
	for _, p := range props {
		args = append(args, "-p", p)
	}
	args = append(args, bin, "-test.run=^$")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	out, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput()
	took := time.Since(start)
	if ctx.Err() != nil {
		t.Fatalf("the start never ended (%s): %s\n%s", took, out, u.status())
	}
	return u, took, err
}

func (u transient) show(prop string) string {
	out, _ := exec.Command("systemctl", "--user", "show", "-p", prop, "--value", u.unit).Output()
	return strings.TrimSpace(string(out))
}

func (u transient) status() string {
	out, _ := exec.Command("systemctl", "--user", "status", "--no-pager", "-n", "20", u.unit).CombinedOutput()
	return string(out)
}

// The units' numbers set down: floor 2 s, extension 2 s, sample 200 ms. A
// start that keeps moving outlives the floor three times over.
func TestAStartThatKeepsProgressingOutlivesTheFloor(t *testing.T) {
	u, took, err := transientUnit(t, "progressing", "TimeoutStartSec=2s")
	if err != nil {
		t.Fatalf("a progressing start failed after %s: %v\n%s", took, err, u.status())
	}
	if took < 5*time.Second {
		t.Fatalf("READY after %s; the fixture moves for 6 s", took)
	}
	if got := u.show("ActiveState"); got != "active" {
		t.Fatalf("ActiveState=%s\n%s", got, u.status())
	}
}

func TestAStartWhoseCounterFreezesTimesOut(t *testing.T) {
	u, took, err := transientUnit(t, "frozen", "TimeoutStartSec=2s")
	if err == nil {
		t.Fatalf("a frozen start was reported ready after %s", took)
	}
	if got := u.show("Result"); got != "timeout" {
		t.Fatalf("Result=%s after %s\n%s", got, took, u.status())
	}
	if took > 5*time.Second {
		t.Fatalf("a start frozen at 1 s ran %s; the last extension should end it near 3 s", took)
	}
}

func TestAEndpointThatStopsAnsweringIsKilledByTheWatchdogWithAStackDump(t *testing.T) {
	u, took, err := transientUnit(t, "wedges", "WatchdogSec=2s", "WatchdogSignal=SIGQUIT")
	if err != nil {
		t.Fatalf("the fixture never got ready (%s): %v\n%s", took, err, u.status())
	}
	deadline := time.Now().Add(15 * time.Second)
	for u.show("Result") != "watchdog" {
		if time.Now().After(deadline) {
			t.Fatalf("Result=%s 15 s after the endpoint wedged\n%s", u.show("Result"), u.status())
		}
		time.Sleep(100 * time.Millisecond)
	}
	for u.show("ExecMainCode") == "0" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := u.show("ExecMainStatus"); got != "2" {
		t.Fatalf("ExecMainStatus=%s, want 2 (Go's exit after SIGQUIT's goroutine dump)\n%s", got, u.status())
	}
}
