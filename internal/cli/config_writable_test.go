package cli

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/config"
)

func TestAConfigWriteIsRefusedWhenTheConfigIsABaseAlone(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	l := &config.Loaded{Bases: []string{"/nix/store/x-figaro-base"}, ReadOnly: true}
	err := refuseConfigWrite(l, "keys bind")
	if err == nil || !strings.Contains(err.Error(), "/nix/store/x-figaro-base") || !strings.Contains(err.Error(), "keys bind") {
		t.Fatalf("got %v", err)
	}
}

func TestAConfigWriteIsRefusedWhenWhoseDaemonCannotBeTold(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_NO_SELF_SPAWN", "1")
	if err := refuseConfigWrite(&config.Loaded{}, "provider login"); err == nil || !strings.Contains(err.Error(), "cannot be told") {
		t.Fatalf("got %v", err)
	}
}

func TestAConfigWriteGoesAheadWhenTheDaemonIsYours(t *testing.T) {
	run := t.TempDir()
	t.Setenv("FIGARO_RUNTIME_DIR", run)
	t.Setenv("FIGARO_NO_SELF_SPAWN", "")
	if err := refuseConfigWrite(&config.Loaded{}, "keys bind"); err != nil {
		t.Fatalf("no daemon and self-spawn on: %v", err)
	}
	t.Setenv("FIGARO_NO_SELF_SPAWN", "1")
	ln, err := net.Listen("unix", filepath.Join(run, "angelus.sock"))
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	if err := refuseConfigWrite(&config.Loaded{}, "keys bind"); err != nil {
		t.Fatalf("a daemon socket you own: %v", err)
	}
}
