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
)

func (r drainRoute) String() string {
	if r == drainThroughUnit {
		return "restart through the unit; running tool calls finish first"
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
			return 0, fmt.Errorf("this runs inside %s (pid %d), which a restart through the unit stops and waits on: run figaro upgrade --drain from a shell", unit.Name, at.daemonPID)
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
