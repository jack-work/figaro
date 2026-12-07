//go:build !windows

package cli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jack-work/figaro/internal/toolcgroup"
)

type drainRoute int

const (
	drainThroughUnit drainRoute = iota
	drainStopAndStart
	drainDetached
)

func (r drainRoute) String() string {
	switch r {
	case drainThroughUnit:
		return "restart through the unit; running tool calls finish first"
	case drainDetached:
		return "this runs inside the unit it restarts, so a transient unit does the restart once this call returns"
	}
	return "stop the angelus, which lets running tool calls finish, then start the new build"
}

type drainSite struct {
	daemonPID int
	inside    bool
}

func planDrain(unit *daemonUnit, at drainSite) (drainRoute, error) {
	if at.inside {
		if unit != nil {
			return drainDetached, nil
		}
		return 0, fmt.Errorf("this runs inside the angelus it would restart (pid %d), and no unit governs that angelus to hand the restart to: run figaro upgrade --drain from a shell", at.daemonPID)
	}
	if unit != nil {
		return drainThroughUnit, nil
	}
	return drainStopAndStart, nil
}

func descendsFrom(parent func(pid int) int, self, ancestor int) bool {
	if ancestor <= 1 {
		return false
	}
	for pid, hops := self, 0; pid > 1 && hops < 4096; hops++ {
		if pid == ancestor {
			return true
		}
		pid = parent(pid)
	}
	return false
}

func withinCgroup(own, unit string) bool {
	if own == "" || unit == "" || unit == "/" {
		return false
	}
	return own == unit || strings.HasPrefix(own, strings.TrimSuffix(unit, "/")+"/")
}

func parentPID(pid int) int {
	p, ok := readProc(pid)
	if !ok {
		return 0
	}
	return p.PPID
}

func liveDrainSite(unit *daemonUnit) drainSite {
	var at drainSite
	if unit != nil {
		at.daemonPID = unit.MainPID
		if own, err := toolcgroup.ProcCgroupOf(os.Getpid()); err == nil && withinCgroup(own, unit.CGroup) {
			at.inside = true
		}
	} else if pid, err := liveDaemonPID(); err == nil {
		at.daemonPID = pid
	}
	if descendsFrom(parentPID, os.Getpid(), at.daemonPID) {
		at.inside = true
	}
	return at
}

type unitRestart struct {
	run   func(name string, args ...string) ([]byte, error)
	show  func() *daemonUnit
	every time.Duration
	say   io.Writer
}

func liveUnitRestart(u *daemonUnit) unitRestart {
	return unitRestart{
		run: func(name string, args ...string) ([]byte, error) {
			return exec.Command(name, args...).CombinedOutput()
		},
		show:  func() *daemonUnit { return showDaemonUnit(u.Name, u.Scope) },
		every: time.Second,
		say:   stderrw,
	}
}

func (r unitRestart) restart(u *daemonUnit) error {
	fmt.Fprintf(r.say, "restarting %s: running tool calls finish first, for up to a minute\n", u.Name)
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := r.run("systemctl", "--user", "restart", u.Name)
		done <- result{out, err}
	}()
	said := u.Status
	tick := time.NewTicker(r.every)
	defer tick.Stop()
	for {
		select {
		case res := <-done:
			if res.err == nil {
				return nil
			}
			msg := strings.TrimSpace(string(res.out))
			if msg == "" {
				msg = res.err.Error()
			}
			return fmt.Errorf("systemctl --user restart %s: %s; %s", u.Name, msg, journalHint(u))
		case <-tick.C:
			if cur := r.show(); cur != nil && cur.Status != "" && cur.Status != said {
				said = cur.Status
				fmt.Fprintf(r.say, "%s: %s\n", u.Name, said)
			}
		}
	}
}

var detachedUpgradeEnv = []string{
	"PATH", "HOME", "TMPDIR", "TMUX_TMPDIR", "DBUS_SESSION_BUS_ADDRESS",
	"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME",
	"FIGARO_RUNTIME_DIR", "FIGARO_STATE_DIR", "FIGARO_CONFIG_DIR", "FIGARO_CONFIG_BASE", "FIGARO_CACHE_DIR",
	"FIGARO_DEV_ROOT", "FIGARO_TROUPE", "FIGARO_NO_SELF_SPAWN",
	"FIGARO_HUSH_APP", "FIGARO_HUSH_DIR", "FIGARO_LOG_LEVEL",
}

func upgradeUnitName(u *daemonUnit) string {
	return strings.TrimSuffix(u.Name, ".service") + "-upgrade.service"
}

func detachedUpgradeArgv(u *daemonUnit, self, to string, o upgradeOptions, set func(string) bool) []string {
	argv := []string{"systemd-run", "--user", "--quiet", "--collect",
		"--unit=" + upgradeUnitName(u), "--service-type=exec",
		"--setenv=FIGARO_SYSTEMD_UNIT=" + u.Name}
	for _, k := range detachedUpgradeEnv {
		if set(k) {
			argv = append(argv, "--setenv="+k)
		}
	}
	argv = append(argv, "--", self, "upgrade", "--drain", "--to", to)
	if o.ifChanged {
		argv = append(argv, "--if-changed")
	}
	if o.tmuxSocket != "" {
		argv = append(argv, "--tmux-socket", o.tmuxSocket)
	}
	return argv
}

func detachUpgrade(u *daemonUnit, to string, o upgradeOptions) {
	self, err := os.Executable()
	if err != nil {
		die("find this figaro's own binary to hand the restart to: %s", err)
	}
	set := func(k string) bool { _, ok := os.LookupEnv(k); return ok }
	argv := detachedUpgradeArgv(u, self, to, o, set)
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		die("hand the restart to %s: %s: %s", upgradeUnitName(u), err, strings.TrimSpace(string(out)))
	}
	fmt.Fprintf(stdout, "restart queued: %s restarts %s on %s once this call returns; running tool calls finish first. Follow it with journalctl --user -u %s\n",
		upgradeUnitName(u), u.Name, to, upgradeUnitName(u))
}
