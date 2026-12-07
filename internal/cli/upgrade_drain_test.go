//go:build !windows

package cli

import (
	"bytes"
	"errors"
	"slices"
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
		{"inside the unit it hands the restart off", unit, drainSite{daemonPID: 40, inside: true}, drainDetached, ""},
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

// The detached upgrade addresses the same angelus, store and tmux server as
// the call that queued it, and carries nothing that says which aria asked or
// any secret: its environment lands in a unit anyone on the box can show.
func TestTheDetachedUpgradeCarriesWhichAngelusNotWhoAsked(t *testing.T) {
	u := &daemonUnit{Name: "figaro.service", Scope: "user"}
	present := map[string]bool{
		"PATH": true, "XDG_RUNTIME_DIR": true, "FIGARO_RUNTIME_DIR": true, "FIGARO_STATE_DIR": true,
		"DBUS_SESSION_BUS_ADDRESS": true,
		"FIGARO_ARIA":              true, "FIGARO_CALLER": true, "FIGARO_HUSH_PASSPHRASE": true, "ANTHROPIC_API_KEY": true, "NOTIFY_SOCKET": true,
	}
	argv := detachedUpgradeArgv(u, "/nix/store/a-figaro/bin/figaro", "/home/g/.nix-profile/bin/figaro",
		upgradeOptions{drain: true, ifChanged: true, tmuxSocket: "work"}, func(k string) bool { return present[k] })
	line := strings.Join(argv, " ")
	for _, want := range []string{
		"systemd-run --user --quiet --collect --unit=figaro-upgrade.service --service-type=exec",
		"--setenv=FIGARO_SYSTEMD_UNIT=figaro.service",
		"--setenv=PATH ", "--setenv=XDG_RUNTIME_DIR ", "--setenv=FIGARO_RUNTIME_DIR ", "--setenv=FIGARO_STATE_DIR ",
		"--setenv=DBUS_SESSION_BUS_ADDRESS ",
		"-- /nix/store/a-figaro/bin/figaro upgrade --drain --to /home/g/.nix-profile/bin/figaro --if-changed --tmux-socket work",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("argv lacks %q:\n%s", want, line)
		}
	}
	for _, never := range []string{"FIGARO_ARIA", "FIGARO_CALLER", "FIGARO_HUSH_PASSPHRASE", "ANTHROPIC_API_KEY", "NOTIFY_SOCKET", "--force", "--wait"} {
		if strings.Contains(line, never) {
			t.Errorf("argv carries %s:\n%s", never, line)
		}
	}
	for _, a := range argv {
		if k, ok := strings.CutPrefix(a, "--setenv="); ok && strings.Contains(k, "=") && !strings.HasPrefix(k, "FIGARO_SYSTEMD_UNIT=") {
			t.Errorf("%s puts a value on the command line; name it and let systemd-run read it", a)
		}
	}
}

func TestTheDetachedUpgradeCarriesBothConfigLayers(t *testing.T) {
	for _, k := range []string{"FIGARO_CONFIG_DIR", "FIGARO_CONFIG_BASE"} {
		if !slices.Contains(detachedUpgradeEnv, k) {
			t.Errorf("%s is not handed to the detached upgrade", k)
		}
	}
}
