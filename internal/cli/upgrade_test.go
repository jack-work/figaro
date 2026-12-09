//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A process tree the way /proc shows a few tmux panes: figaro as a pane's own
// process, figaro under the pane's shell, figaro under nix develop's bash
// under the pane's shell, a pane with no figaro at all, and the daemon (which
// lives under no pane but must never be taken for a client if it did).
func upgradeFixture() ([]tmuxPane, procTable) {
	procs := []procInfo{
		{PID: 100, PPID: 1, Exe: "/nix/store/x-figaro/bin/figaro", Argv: []string{"figaro", "listen"}, Cwd: "/home/g", Stdin: "/dev/pts/1", Env: []string{"FIGARO_DEV_ROOT=/var/tmp/d"}},
		{PID: 200, PPID: 1, PGRP: 200, TPGID: 200, Exe: "/usr/bin/fish", Argv: []string{"-fish"}},
		{PID: 201, PPID: 200, Exe: "/nix/store/x-figaro/bin/figaro", Argv: []string{"figaro", "send", "--id", "abc", "--", "it's late"}, Cwd: "/w", Stdin: "/dev/pts/2"},
		{PID: 300, PPID: 1, Exe: "/usr/bin/fish", Argv: []string{"-fish"}},
		{PID: 301, PPID: 300, Exe: "/usr/bin/bash", Argv: []string{"bash"}},
		{PID: 302, PPID: 301, Exe: "/var/tmp/figaro-dev/bin/figaro", Argv: []string{"figaro", "form", "listen"}, Stdin: "/dev/pts/3"},
		{PID: 400, PPID: 1, Exe: "/usr/bin/fish", Argv: []string{"-fish"}},
		{PID: 401, PPID: 400, Exe: "/usr/bin/vim", Argv: []string{"vim"}},
		{PID: 500, PPID: 1, Exe: "/usr/bin/fish", Argv: []string{"-fish"}},
		{PID: 501, PPID: 500, Exe: "/nix/store/x-figaro/bin/figaro", Argv: []string{"figaro", "send", "--stdin"}, Stdin: "pipe:[77]"},
		{PID: 600, PPID: 1, Exe: "/usr/bin/fish", Argv: []string{"-fish"}},
		{PID: 601, PPID: 600, Exe: "/nix/store/x-figaro/bin/figaro", Argv: []string{"figaro", "upgrade"}, Stdin: "/dev/pts/6"},
		{PID: 700, PPID: 1, Exe: "/nix/store/x-figaro/bin/figaro", Daemon: true},
	}
	t := procTable{byPID: map[int]procInfo{}, children: map[int][]int{}}
	for _, p := range procs {
		t.byPID[p.PID] = p
		t.children[p.PPID] = append(t.children[p.PPID], p.PID)
	}
	panes := []tmuxPane{
		{ID: "%1", PID: 100, Command: "figaro"},
		{ID: "%2", PID: 200, Command: "figaro"},
		{ID: "%3", PID: 300, Command: "bash"},
		{ID: "%4", PID: 400, Command: "vim"},
		{ID: "%5", PID: 500, Command: "figaro"},
		{ID: "%6", PID: 600, Command: "figaro"},
		{ID: "%7", PID: 700, Command: "figaro"},
	}
	return panes, t
}

func TestUpgradeFindsFigaroInEveryPaneShapeAndNothingElse(t *testing.T) {
	panes, procs := upgradeFixture()
	clients, skipped := findClients(panes, procs, 601)
	byPane := map[string]paneClient{}
	for _, c := range clients {
		byPane[c.Pane] = c
	}
	if _, ok := byPane["%4"]; ok {
		t.Fatal("a pane running vim was taken for a figaro client")
	}
	if _, ok := byPane["%7"]; ok {
		t.Fatal("the daemon was taken for a client")
	}
	if _, ok := byPane["%6"]; ok {
		t.Fatal("the pane running this upgrade was planned for a restart")
	}
	if len(skipped) != 1 || !strings.HasPrefix(skipped[0], "%6") {
		t.Fatalf("this upgrade's own pane is named as skipped: got %v", skipped)
	}
	if c := byPane["%1"]; !c.Own || c.Cwd != "/home/g" || len(c.Env) != 1 {
		t.Fatalf("figaro as the pane's process: %+v", c)
	}
	if c := byPane["%2"]; c.Own || c.ShellPID != 200 || c.Shell != "fish" {
		t.Fatalf("figaro under the pane's shell: %+v", c)
	}
	if c := byPane["%3"]; c.ShellPID != 301 || c.Shell != "bash" {
		t.Fatalf("figaro under nix develop's bash: the shell to type into is bash: %+v", c)
	}
	if c := byPane["%5"]; !c.StdinPiped {
		t.Fatalf("a piped figaro: %+v", c)
	}
}

func TestUpgradePlanRespawnsWhatItCanReplayAndLeavesTheRest(t *testing.T) {
	panes, procs := upgradeFixture()
	clients, _ := findClients(panes, procs, 601)
	want := map[string]upgradeAction{"%1": upgradeRespawn, "%2": upgradeRespawn, "%3": upgradeRespawn, "%5": upgradeLeave}
	for _, c := range clients {
		s := planClient(c)
		if s.Action != want[c.Pane] {
			t.Errorf("%s (%v): got %s (%s), want %s", c.Pane, c.Argv, s.Action, s.Reason, want[c.Pane])
		}
	}
	orphan := paneClient{Pane: "%9", Argv: []string{"figaro"}}
	if s := planClient(orphan); s.Action != upgradeLeave {
		t.Errorf("figaro neither the pane's process nor a shell's child is left alone: got %s", s.Action)
	}
	stdin := paneClient{Pane: "%9", Own: true, Argv: []string{"figaro", "--stdin"}}
	if s := planClient(stdin); s.Action != upgradeLeave {
		t.Errorf("--stdin is not replayed: got %s", s.Action)
	}
}

// What upgrade types into a pane must reach the program as the argv it read
// from /proc, in every shell it types into.
func TestUpgradeQuotingRoundTripsThroughTheShell(t *testing.T) {
	argv := []string{"figaro", "send", "--id", "abc", "--", "it's late", `back\slash`, "$HOME", "two  spaces", "", "a;b|c"}
	for _, shell := range []string{"sh", "bash", "fish"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("%s not installed; skipped", shell)
			continue
		}
		line := commandLineFor(argv[1:], shell)
		script := "for a in " + line + "; printf '%s\\0' \"$a\"; end"
		if shell != "fish" {
			script = "for a in " + line + "; do printf '%s\\0' \"$a\"; done"
		}
		out, err := exec.Command(path, "-c", script).Output()
		if err != nil {
			t.Fatalf("%s: %v", shell, err)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		if strings.Join(got, "|") != strings.Join(argv[1:], "|") {
			t.Errorf("%s: %q came back as %q", shell, argv[1:], got)
		}
	}
}

// An upgrade must not cut a running turn or drop a queued prompt: it waits
// for the arias to go quiet, and refuses when they don't unless forced.
func TestUpgradeWaitsForRunningTurnsAndRefusesWithoutForce(t *testing.T) {
	calls := 0
	quietAfterTwo := func() ([]string, error) {
		calls++
		if calls <= 2 {
			return []string{"able-baker (a long turn)"}, nil
		}
		return nil, nil
	}
	if err := waitQuiet(upgradeOptions{wait: time.Second}, quietAfterTwo, time.Millisecond); err != nil {
		t.Fatalf("a turn that ends inside the wait: %v", err)
	}
	if calls != 3 {
		t.Fatalf("asked %d times, want 3", calls)
	}

	busy := func() ([]string, error) { return []string{"able-baker (a long turn)"}, nil }
	err := waitQuiet(upgradeOptions{wait: 5 * time.Millisecond}, busy, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "able-baker") || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("a turn still running is refused, naming the aria and --force: %v", err)
	}
	if err := waitQuiet(upgradeOptions{wait: 5 * time.Millisecond, force: true}, busy, time.Millisecond); err != nil {
		t.Fatalf("--force goes ahead: %v", err)
	}
}

// A pager stopped mid-edit prints how many form edits went unconfirmed; the
// upgrade repeats those lines so they are not lost with the pane's scrollback.
func TestUpgradeCollectsUnconfirmedEditLines(t *testing.T) {
	screen := "bash-5.3$ figaro\n2 form edit(s) to @notes were not confirmed\nbash-5.3$ \n"
	got := unconfirmedLines("%3", screen)
	if len(got) != 1 || got[0] != "%3: 2 form edit(s) to @notes were not confirmed" {
		t.Fatalf("got %q", got)
	}
	if got := unconfirmedLines("%3", "bash-5.3$ \n"); len(got) != 0 {
		t.Fatalf("nothing to repeat: got %q", got)
	}
}

// A command line is replayed with send-keys -l, which delivers every byte as a
// keystroke: the terminal acts on a control character (^C aborts, ^U kills
// the line, CR submits, ESC and CSI drive the line editor) before the shell's
// quoting ever sees it. So an argv holding one is never typed again; the
// pane is named instead. argv here is what any local process can choose.
func TestUpgradeNeverTypesACommandLineThatHoldsAControlCharacter(t *testing.T) {
	for _, arg := range []string{"x\x03rm -rf ~\r", "a\rb", "\x1b[200~", "csi\u009bJ", "del\x7f", "nl\n", "bad\xffutf8"} {
		c := paneClient{Pane: "%9", ShellPID: 200, Shell: "bash", Argv: []string{"figaro", "listen", arg}}
		if s := planClient(c); s.Action != upgradeLeave {
			t.Errorf("%q: got %s (%s), want leave", arg, s.Action, s.Reason)
		}
		sent := paneClient{Pane: "%9", ShellPID: 200, Shell: "bash", Attends: "abc", Argv: []string{"figaro", "send", "--", arg}}
		if s := planClient(sent); s.Action == upgradeRespawn && holdsControl(strings.Join(s.Argv, " ")) {
			t.Errorf("%q: would type %q", arg, s.Argv)
		}
	}
	if got := shownArgv([]string{"figaro\x03rm", "\x1b]0;x\x07", "\u009b2J"}); holdsControl(got) {
		t.Errorf("the report would write a control character to the terminal: %q", got)
	}
	clean := paneClient{Pane: "%9", ShellPID: 200, Shell: "bash", Argv: []string{"figaro", "listen", "ünïcode-it's-fine"}}
	if s := planClient(clean); s.Action != upgradeRespawn {
		t.Errorf("a printable command line is still replayed: got %s (%s)", s.Action, s.Reason)
	}
}

// respawn-pane -e K=V puts the value on tmux's command line, which every local
// process can read in /proc. Only figaro's non-secret variables are carried
// over; a key or passphrase in the client's environment is dropped and named.
func TestUpgradeNeverCarriesASecretIntoTheTmuxCommandLine(t *testing.T) {
	environ := []string{
		"PATH=/run/current-system/sw/bin",
		"FIGARO_RUNTIME_DIR=/run/user/1000/figaro",
		"FIGARO_GATEWAY_API_KEY=sk-live-0123456789",
		"FIGARO_HUSH_PASSPHRASE=correct horse battery staple",
		"FIGARO_SOMETHING_NEW=maybe-secret",
		"HOME=/home/g",
	}
	kept, dropped := replayableEnv(environ)
	c := paneClient{Pane: "%2", Own: true, Cwd: "/home/g", Env: kept, DroppedEnv: dropped, Argv: []string{"figaro", "form", "listen", "abc"}}
	argv := strings.Join(respawnArgs(upgradeStep{Client: c, Argv: c.Argv}), "\x00")
	for _, secret := range []string{"sk-live-0123456789", "correct horse battery staple", "maybe-secret", "FIGARO_GATEWAY_API_KEY", "FIGARO_HUSH_PASSPHRASE"} {
		if strings.Contains(argv, secret) {
			t.Errorf("%q reached the tmux command line: %q", secret, argv)
		}
	}
	for _, carried := range []string{"PATH=/run/current-system/sw/bin", "FIGARO_RUNTIME_DIR=/run/user/1000/figaro"} {
		if !strings.Contains(argv, carried) {
			t.Errorf("%q should be carried over: %q", carried, argv)
		}
	}
	want := "FIGARO_GATEWAY_API_KEY FIGARO_HUSH_PASSPHRASE FIGARO_SOMETHING_NEW"
	if got := strings.Join(dropped, " "); got != want {
		t.Errorf("dropped and named: got %q, want %q", got, want)
	}
	if strings.Contains(strings.Join(dropped, " "), "sk-live") {
		t.Error("a dropped variable is named, never shown with its value")
	}
}

// The home-manager activation passes --if-changed: a switch that leaves the
// figaro build where it was restarts nothing. Only the build serving the
// socket decides; a record of an earlier switch can go stale (a hand-edited
// unit, a rollback) and must never skip a needed restart.
func TestIfChangedAsksTheServingBuildNotARecord(t *testing.T) {
	state := t.TempDir()
	t.Setenv("FIGARO_STATE_DIR", state)
	dir := t.TempDir()
	exe := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old, next := exe("figaro-old"), exe("figaro-new")
	profile := filepath.Join(dir, "profile-figaro")
	if err := os.Symlink(next, profile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "switched-to"), []byte(next+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := upgradeOptions{ifChanged: true}
	serving := func(p string) func() string { return func() string { return p } }
	if switchedAlready(o, next, serving(old)) {
		t.Error("a stale switched-to naming the new build skipped the restart while the old one serves")
	}
	if !switchedAlready(o, next, serving(next)) {
		t.Error("the build already serving is a no-op")
	}
	if !switchedAlready(o, profile, serving(next)) {
		t.Error("a link to the serving build is the same build")
	}
	if switchedAlready(o, next, serving("")) {
		t.Error("with nothing serving, nothing is known to be running")
	}
	if switchedAlready(upgradeOptions{}, next, serving(next)) {
		t.Error("without --if-changed the same build still restarts")
	}
	if switchedAlready(upgradeOptions{ifChanged: true, dryRun: true}, next, serving(next)) {
		t.Error("a dry run still prints the plan")
	}
}

// tmux respawn-pane runs a single command argument through a shell and execs
// two or more directly. A one-word argv is respawned through env, so tmux
// never hands it to a shell and a metacharacter in it is never interpreted.
func TestUpgradeNeverRespawnsAOneWordCommandThroughAShell(t *testing.T) {
	word := "figaro;touch ${HOME}/pwned"
	c := paneClient{Pane: "%2", Own: true, Cwd: "/home/g", Argv: []string{word}}
	s := planClient(c)
	if s.Action != upgradeRespawn {
		t.Fatalf("a one-word command line is still respawned: got %s (%s)", s.Action, s.Reason)
	}
	args := respawnArgs(s)
	i := 0
	for i < len(args) && args[i] != "--" {
		i++
	}
	command := args[i+1:]
	if len(command) < 2 {
		t.Fatalf("tmux would run %q through a shell: %q", command, args)
	}
	if command[len(command)-1] != word {
		t.Fatalf("the word reaches the program unchanged: %q", command)
	}

	assignment := paneClient{Pane: "%2", Own: true, Argv: []string{"PATH=/tmp/evil"}}
	if s := planClient(assignment); s.Action != upgradeLeave {
		t.Errorf("a one-word command env would take for an assignment is left: got %s", s.Action)
	}
}

// An own-pane figaro dies with its session, so its binding cannot outlive the
// respawn on its own: the respawn must carry it.
func TestUpgradeRespawnCarriesAnOwnPanesAttendance(t *testing.T) {
	c := paneClient{Pane: "%3", Own: true, Argv: []string{"figaro", "listen"}, Cwd: "/tmp", Attends: "0123456789abcdef0123456789abcdef"}
	args := respawnArgs(upgradeStep{Client: c, Argv: c.Argv})
	want := handedAttendanceEnv + "=0123456789abcdef0123456789abcdef"
	if !slices.Contains(args, want) {
		t.Fatalf("respawn-pane %v does not hand the attendance on (%s)", args, want)
	}
	c.Attends = ""
	for _, a := range respawnArgs(upgradeStep{Client: c, Argv: c.Argv}) {
		if strings.HasPrefix(a, handedAttendanceEnv+"=") {
			t.Fatalf("an unattended pane was handed an attendance: %v", a)
		}
	}
}

// Gluck's 0.54.4 -> 0.55.6 upgrade planned to type `figaro -- <prompt>` into
// three panes again, which sends the prompt a second time. A client that
// sent a prompt comes back as a listen on the aria it sent to, and one that
// cannot name that aria is left alone.
func TestUpgradeNeverSendsAPromptAgain(t *testing.T) {
	bound := "0123456789abcdef0123456789abcdef"
	cases := []struct {
		name string
		c    paneClient
		want []string
	}{
		{"bare form in a shell", paneClient{Pane: "%1", ShellPID: 10, Shell: "fish", Attends: bound, Argv: []string{"figaro", "--", "ship it"}}, []string{"figaro", "listen", bound}},
		{"bare form as the pane", paneClient{Pane: "%2", Own: true, Attends: bound, Argv: []string{"figaro", "-l", "--", "ship it"}}, []string{"figaro", "listen", bound}},
		{"send --id names its aria", paneClient{Pane: "%3", ShellPID: 10, Shell: "bash", Attends: bound, Argv: []string{"figaro", "send", "--id", "abc12", "--", "ship it"}}, []string{"figaro", "listen", "abc12"}},
		{"send's positional target", paneClient{Pane: "%4", ShellPID: 10, Shell: "bash", Argv: []string{"figaro", "--no-bind", "qua", "-O", "sonn5", "able-baker", "--", "ship it"}}, []string{"figaro", "listen", "able-baker"}},
		{"bare --id=", paneClient{Pane: "%5", ShellPID: 10, Shell: "bash", Argv: []string{"figaro", "--id=abc12", "--", "ship it"}}, []string{"figaro", "listen", "abc12"}},
		{"fork follows the binding it moved", paneClient{Pane: "%6", ShellPID: 10, Shell: "bash", Attends: bound, Argv: []string{"figaro", "fork", "abc12", "--", "ship it"}}, []string{"figaro", "listen", bound}},
	}
	for _, tc := range cases {
		s := planClient(tc.c)
		if s.Action != upgradeRespawn || !slices.Equal(s.Argv, tc.want) {
			t.Errorf("%s: got %s %q (%s), want respawn %q", tc.name, s.Action, s.Argv, s.Reason, tc.want)
		}
		if slices.Contains(s.Argv, "ship it") || slices.Contains(s.Argv, "--") {
			t.Errorf("%s: the prompt would be sent again: %q", tc.name, s.Argv)
		}
		if tc.c.Own && slices.Contains(respawnArgs(s), "ship it") {
			t.Errorf("%s: respawn-pane carries the prompt: %q", tc.name, respawnArgs(s))
		}
	}
	lost := paneClient{Pane: "%7", ShellPID: 10, Shell: "bash", Argv: []string{"figaro", "--", "ship it"}}
	if s := planClient(lost); s.Action != upgradeLeave {
		t.Errorf("a prompt with no aria to listen to is left: got %s %q", s.Action, s.Argv)
	}
	listen := paneClient{Pane: "%8", ShellPID: 10, Shell: "bash", Argv: []string{"figaro", "listen", "abc12"}}
	if s := planClient(listen); s.Action != upgradeRespawn || !slices.Equal(s.Argv, listen.Argv) {
		t.Errorf("a listen is typed again as it was: got %s %q", s.Action, s.Argv)
	}
}

// Since 0.54.3 a listen, and a send whose pager is up, reconnects to the next
// angelus on its own; 31 such clients did so in Gluck's upgrade while the
// plan restarted 14 of them.
func TestUpgradeKeepsAClientThatFollowsTheNewAngelusByItself(t *testing.T) {
	for _, release := range []string{"0.54.3", "0.55.6", "v0.55.0", "1.0.0"} {
		c := paneClient{Pane: "%1", ShellPID: 10, Shell: "bash", Release: release, Argv: []string{"figaro", "--", "ship it"}}
		if s := planClient(c); s.Action != upgradeKeep {
			t.Errorf("%s: got %s (%s), want keep", release, s.Action, s.Reason)
		}
	}
	for _, release := range []string{"0.54.2", "v0.53.9", "", "(devel)", "dev-38a566469655"} {
		c := paneClient{Pane: "%1", ShellPID: 10, Shell: "bash", Release: release, Argv: []string{"figaro", "listen"}}
		if s := planClient(c); s.Action != upgradeRespawn {
			t.Errorf("%q: got %s (%s), want respawn", release, s.Action, s.Reason)
		}
	}
}

func TestUpgradeAsksEachBuildItsReleaseOnce(t *testing.T) {
	clients := []paneClient{{Exe: "/a/figaro"}, {Exe: "/b/figaro"}, {Exe: "/a/figaro"}}
	asked := map[string]int{}
	recordReleases(clients, func(exe string) string {
		asked[exe]++
		return map[string]string{"/a/figaro": "0.54.2", "/b/figaro": "0.55.6"}[exe]
	})
	if asked["/a/figaro"] != 1 || asked["/b/figaro"] != 1 {
		t.Errorf("asked %v", asked)
	}
	if clients[0].Release != "0.54.2" || clients[1].Release != "0.55.6" || clients[2].Release != "0.54.2" {
		t.Errorf("got %+v", clients)
	}
}
