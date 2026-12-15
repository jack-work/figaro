package cli

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/migration"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/store/storetest"
)

type offlineDoctor struct {
	name string
	run  func() error
}

func offlineDoctors(snapshot string) []offlineDoctor {
	return []offlineDoctor{
		{"gc", func() error { return runDoctorGC(true) }},
		{"librettos", func() error { return runDoctorLibrettos(true) }},
		{"toolcalls", func() error { return runDoctorToolCalls(true) }},
		{"prune-channel-dirs", func() error { return runDoctorPruneChannelDirs(true, false) }},
		{"normalize --from", func() error { return runDoctorNormalizeOffline(snapshot, false, false) }},
	}
}

func offlineDoctorFixture(t *testing.T) (snapshot string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FIGARO_STATE_DIR", filepath.Join(dir, "state"))
	t.Setenv("FIGARO_RUNTIME_DIR", filepath.Join(dir, "run"))
	old := stdout
	stdout = io.Discard
	t.Cleanup(func() { stdout = old })
	return filepath.Join(dir, "snap", "arias")
}

// Under socket activation every connect starts a daemon, so asking the endpoint
// whether a daemon runs started one, and the check then refused itself.
// Offline checks ask the store lock instead.
func TestOfflineDoctorStartsNoDaemon(t *testing.T) {
	snapshot := offlineDoctorFixture(t)
	for _, root := range []string{boot.AriaRoot(), snapshot} {
		be, err := store.NewXwalBackend(root, 0)
		if err != nil {
			t.Fatal(err)
		}
		be.Close()
	}
	if err := os.MkdirAll(boot.AngelusRuntimeDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", boot.AngelusSocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var dials atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			c.Close()
		}
	}()
	for _, d := range offlineDoctors(snapshot) {
		if err := d.run(); err != nil {
			t.Errorf("doctor %s on a free store: %v", d.name, err)
		}
		if n := dials.Load(); n != 0 {
			t.Fatalf("doctor %s dialed the endpoint %d time(s): under socket activation that starts a daemon", d.name, n)
		}
	}
}

// The lock is held from before the first migration: a check refused for a
// held store has not created, migrated or opened anything.
func TestOfflineDoctorRefusesAHeldStoreBeforeTouchingIt(t *testing.T) {
	snapshot := offlineDoctorFixture(t)
	for _, root := range []string{boot.AriaRoot(), snapshot} {
		held, err := boot.ClaimStore(root, boot.StoreLockAngelus)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
	}
	for _, d := range offlineDoctors(snapshot) {
		err := d.run()
		if !errors.Is(err, boot.ErrStoreHeld) || !strings.Contains(err.Error(), "figaro stop") {
			t.Errorf("doctor %s on a held store: %v", d.name, err)
		}
	}
	for _, root := range []string{boot.AriaRoot(), snapshot} {
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s was touched under a held lock: %v", root, err)
		}
	}
}

// An offline open of an older store would run its one-way steps in place,
// where an older build can no longer read it and no arias.prev keeps the
// old shape; a store mid-migration would be opened under its recovery.
// Every offline doctor that opens the store refuses the first; gc, which
// edits the manifest without an open, runs. All refuse the second, and the
// store is left as they found it.
func TestOfflineDoctorLeavesMigrationToTheAngelusStart(t *testing.T) {
	snapshot := offlineDoctorFixture(t)
	for _, root := range []string{boot.AriaRoot(), snapshot} {
		storetest.Conversation(t, root, 2)
		storetest.Generation(t, root, 2)
	}
	before := map[string]map[string]string{}
	for _, root := range []string{boot.AriaRoot(), snapshot} {
		before[root] = storetest.Print(t, root)
	}
	for _, d := range offlineDoctors(snapshot) {
		err := d.run()
		if d.name == "gc" {
			continue
		}
		if !errors.Is(err, migration.ErrNotSettled) {
			t.Errorf("doctor %s on a store with a pending step: %v", d.name, err)
		}
	}
	for root, b := range before {
		if after := storetest.Print(t, root); !maps.Equal(b, after) {
			t.Fatalf("an offline doctor migrated %s in place", root)
		}
	}

	settled := offlineDoctorFixture(t)
	for _, root := range []string{boot.AriaRoot(), settled} {
		be, err := store.NewXwalBackend(root, 0)
		if err != nil {
			t.Fatal(err)
		}
		be.Close()
		if err := os.WriteFile(filepath.Join(filepath.Dir(root), "migration.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range offlineDoctors(settled) {
		if err := d.run(); !errors.Is(err, migration.ErrNotSettled) {
			t.Errorf("doctor %s beside an unfinished migration: %v", d.name, err)
		}
	}
}
