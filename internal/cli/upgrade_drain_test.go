//go:build !windows

package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDrainRefusesForceAndWait(t *testing.T) {
	for _, tc := range []struct {
		name      string
		o         upgradeOptions
		waitGiven bool
		want      string
	}{
		{"drain alone", upgradeOptions{drain: true}, false, ""},
		{"force alone", upgradeOptions{force: true}, true, ""},
		{"drain and force", upgradeOptions{drain: true, force: true}, false, "--drain and --force"},
		{"drain and wait", upgradeOptions{drain: true}, true, "--drain and --wait"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkDrainFlags(tc.o, tc.waitGiven)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err=%v, want it to say %q", err, tc.want)
			}
		})
	}
}

func TestDrainRoutes(t *testing.T) {
	unit := &daemonUnit{Name: "f.service", Scope: "user", MainPID: 40}
	for _, tc := range []struct {
		name  string
		unit  *daemonUnit
		at    drainSite
		route drainRoute
		want  string
	}{
		{"a shell under a unit restarts through it", unit, drainSite{daemonPID: 40}, drainThroughUnit, ""},
		{"a shell with no unit stops and starts", nil, drainSite{daemonPID: 41}, drainStopAndStart, ""},
		{"inside the unit it would wait on itself", unit, drainSite{daemonPID: 40, inside: true}, 0, "inside f.service (pid 40)"},
		{"inside a daemon no unit governs", nil, drainSite{daemonPID: 41, inside: true}, 0, "inside the angelus it would restart (pid 41)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route, err := planDrain(tc.unit, tc.at)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.want == "" && route != tc.route:
				t.Fatalf("route %v, want %v", route, tc.route)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err=%v, want it to say %q", err, tc.want)
			}
		})
	}
}

// A tool call runs in the unit's cgroup (tools/<aria> or tools-<aria> below
// it) and descends from the daemon; either alone puts it inside.
func TestDrainSiteFindsTheCallerInsideTheDaemon(t *testing.T) {
	const unitCG = "/user.slice/user-1000.slice/user@1000.service/app.slice/figaro.service"
	for _, tc := range []struct {
		own  string
		want bool
	}{
		{unitCG, true},
		{unitCG + "/tools-80fc19fe", true},
		{unitCG + "/tools/80fc19fe", true},
		{unitCG + "-upgrade.service", false},
		{"/user.slice/user-1000.slice/user@1000.service/app.slice/tmux-spawn-1.scope", false},
		{"", false},
	} {
		if got := withinCgroup(tc.own, unitCG); got != tc.want {
			t.Errorf("withinCgroup(%q) = %v, want %v", tc.own, got, tc.want)
		}
	}
	if withinCgroup("/anything", "") || withinCgroup("/anything", "/") {
		t.Error("an empty or root ControlGroup took in every process")
	}

	parents := map[int]int{300: 200, 200: 100, 100: 1, 500: 1, 600: 601, 601: 600}
	parent := func(pid int) int { return parents[pid] }
	for _, tc := range []struct {
		self, ancestor int
		want           bool
	}{
		{300, 100, true},
		{300, 300, true},
		{500, 100, false},
		{300, 0, false},
		{300, 1, false},
		{600, 100, false},
	} {
		if got := descendsFrom(parent, tc.self, tc.ancestor); got != tc.want {
			t.Errorf("descendsFrom(%d, %d) = %v, want %v", tc.self, tc.ancestor, got, tc.want)
		}
	}
}

func TestDrainRestartsThroughTheUnitAndFollowsItsStatus(t *testing.T) {
	u := &daemonUnit{Name: "f.service", Scope: "user", Status: "serving"}
	statuses := []string{"serving", "draining", "draining", "copying 1/3 GB", "copying 1/3 GB"}
	release := make(chan struct{})
	var calls [][]string
	var say bytes.Buffer
	shown := 0
	r := unitRestart{
		run: func(name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			<-release
			return nil, nil
		},
		show: func() *daemonUnit {
			cur := *u
			cur.Status = statuses[min(shown, len(statuses)-1)]
			if shown++; shown == len(statuses)+2 {
				close(release)
			}
			return &cur
		},
		every: time.Millisecond,
		say:   &say,
	}
	if err := r.restart(u); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || strings.Join(calls[0], " ") != "systemctl --user restart f.service" {
		t.Fatalf("calls %q, want one systemctl --user restart f.service", calls)
	}
	out := say.String()
	if strings.Count(out, "f.service: draining") != 1 || strings.Count(out, "f.service: copying 1/3 GB") != 1 || strings.Contains(out, "f.service: serving") {
		t.Fatalf("want each new STATUS once:\n%s", out)
	}
}

func TestDrainNamesTheJournalWhenTheRestartFails(t *testing.T) {
	u := &daemonUnit{Name: "f.service", Scope: "user"}
	r := unitRestart{
		run: func(string, ...string) ([]byte, error) {
			return []byte("Job for f.service failed because the control process exited with error code.\n"), errors.New("exit status 1")
		},
		show:  func() *daemonUnit { return u },
		every: time.Hour,
		say:   &bytes.Buffer{},
	}
	err := r.restart(u)
	if err == nil || !strings.Contains(err.Error(), "control process exited") || !strings.Contains(err.Error(), "journalctl --user -u f.service") {
		t.Fatalf("err=%v", err)
	}
}
