//go:build linux

package cli

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type upgradeProbeCase struct {
	Name          string            `json:"name"`
	Unit          map[string]string `json:"unit"`
	SocketListens bool              `json:"socket_listens"`
	To            string            `json:"to"`
	Want          struct {
		Governed bool   `json:"governed"`
		UnitUp   bool   `json:"unit_up"`
		Serving  string `json:"serving"`
		Already  bool   `json:"already"`
		MayDial  bool   `json:"may_dial"`
		Dials    int32  `json:"dials"`
	} `json:"want"`
}

// The --if-changed probe runs for real against a fake systemctl: a unit's
// own state decides, and nothing dials a socket a stopped unit would be
// started by.
func TestTheUpgradeProbeReadsTheUnitWithoutDialing(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "upgrade-probe.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []upgradeProbeCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			rt, err := os.MkdirTemp("", "fprobe")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(rt) })
			other := filepath.Join(rt, "figaro-other")
			if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			exe := map[string]string{"self": self, "other": other, "": ""}
			bin := filepath.Join(rt, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			show := filepath.Join(rt, "show")
			if c.Unit != nil {
				lines := []string{"Id=figaro.service", "LoadState=loaded", "Environment=FIGARO_RUNTIME_DIR=" + rt}
				for k, v := range c.Unit {
					if v == "self" {
						v = itoa(os.Getpid())
					}
					lines = append(lines, k+"="+v)
				}
				if err := os.WriteFile(show, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			script := "#!/bin/sh\ncase \"$*\" in\n*show-environment*) exit 0;;\n*--user*show*) [ -f " + show + " ] && exec cat " + show + ";;\nesac\nexit 1\n"
			if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			t.Setenv("FIGARO_RUNTIME_DIR", rt)
			t.Setenv("FIGARO_SYSTEMD_UNIT", "figaro.service")

			var dials atomic.Int32
			settled := make(chan struct{})
			if c.SocketListens {
				ln, err := net.Listen("unix", filepath.Join(rt, "angelus.sock"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { ln.Close() })
				go func() {
					for {
						conn, err := ln.Accept()
						if err != nil {
							return
						}
						b := make([]byte, 1)
						n, _ := conn.Read(b)
						conn.Close()
						if n == 1 && b[0] == 'S' {
							close(settled)
							return
						}
						dials.Add(1)
					}
				}()
			}

			seen := liveUpgradeProbe().look()
			already := switchedAlready(upgradeOptions{ifChanged: true}, exe[c.To], seen.serving)
			if c.SocketListens {
				sentinel, err := net.Dial("unix", filepath.Join(rt, "angelus.sock"))
				if err != nil {
					t.Fatal(err)
				}
				_, _ = sentinel.Write([]byte("S"))
				sentinel.Close()
				<-settled
			}

			w := c.Want
			if got := seen.unit != nil; got != w.Governed {
				t.Errorf("governed = %v, want %v", got, w.Governed)
			}
			if seen.unitUp != w.UnitUp {
				t.Errorf("unit up = %v, want %v", seen.unitUp, w.UnitUp)
			}
			if !sameOrBothEmpty(seen.serving, exe[w.Serving]) {
				t.Errorf("serving = %q, want %q", seen.serving, exe[w.Serving])
			}
			if already != w.Already {
				t.Errorf("already = %v, want %v", already, w.Already)
			}
			if seen.mayDial() != w.MayDial {
				t.Errorf("may dial = %v, want %v", seen.mayDial(), w.MayDial)
			}
			if got := dials.Load(); got != w.Dials {
				t.Errorf("the probe dialed the socket %d times, want %d", got, w.Dials)
			}
		})
	}
}

func sameOrBothEmpty(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	return sameExecutable(a, b)
}
