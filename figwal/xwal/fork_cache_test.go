package xwal

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/jack-work/figaro/figwal/disk"
)

func forkCacheStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := OpenStore(dir, StoreOptions{Main: "main", IdleUnload: -1})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Trunks.ensureChannel(ChannelSpec{Name: "aux", Kind: ChannelLog}); err != nil {
		t.Fatal(err)
	}
	return s
}

func auxRecords(t *testing.T, s *Store, trunk string) []string {
	t.Helper()
	rs, err := s.RecordsFrom(trunk, "aux", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		out = append(out, string(r.Payload))
	}
	return out
}

// A node's .node, synced, holds every base. A .fork that is still lost (a
// store written before births synced them, a disk that drops it) can be
// missing, empty, or its whole directory gone. Read as they are, the child
// would own its channels from 1 and lose what it inherited; the open after
// the crash must rebuild them from .node instead.
func TestAForkMarkerLostInACrashIsRebuiltFromTheNode(t *testing.T) {
	for _, loss := range []string{"missing", "empty", "dir gone", "missing after a reparent", "torn to a valid prefix"} {
		t.Run(loss, func(t *testing.T) {
			dir := t.TempDir()
			s := forkCacheStore(t, dir)
			a, _ := s.SpawnUnderRoot()
			for range 3 {
				lt, err := s.Append(a, "main", 0, []byte(`"a"`), nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Append(a, "aux", lt, []byte(`"aux-a"`), nil); err != nil {
					t.Fatal(err)
				}
			}
			durableNow(t, s)
			c, err := s.ForkTail(a)
			if err != nil {
				t.Fatal(err)
			}
			if loss == "missing after a reparent" {
				if c, err = s.ForkTail(c); err != nil {
					t.Fatal(err)
				}
				if err := s.Reparent(s.head(c), s.head(a)); err != nil {
					t.Fatal(err)
				}
			}
			key := s.head(c)
			want := auxRecords(t, s, c)
			if len(want) != 3 {
				t.Fatalf("the fork reads %v from aux, want its parent's three records", want)
			}
			mainDir, auxDir := filepath.Join(dir, "main", fsName(key)), filepath.Join(dir, "aux", fsName(key))
			wantBase, err := readForkBaseFile(mainDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Abandon(); err != nil {
				t.Fatal(err)
			}

			switch loss {
			case "missing", "missing after a reparent":
				for _, d := range []string{mainDir, auxDir} {
					if err := os.Remove(filepath.Join(d, ".fork")); err != nil {
						t.Fatal(err)
					}
				}
			case "empty":
				for _, d := range []string{mainDir, auxDir} {
					if err := os.Truncate(filepath.Join(d, ".fork"), 0); err != nil {
						t.Fatal(err)
					}
				}
			case "torn to a valid prefix":
				if err := os.WriteFile(filepath.Join(auxDir, ".fork"), []byte("base=1"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "dir gone":
				if err := os.RemoveAll(auxDir); err != nil {
					t.Fatal(err)
				}
			}

			s = forkCacheStore(t, dir)
			defer s.Close()
			if got := auxRecords(t, s, c); !slices.Equal(got, want) {
				t.Fatalf("after the crash the fork reads %v from aux, want %v", got, want)
			}
			if got, err := readForkBaseFile(mainDir); err != nil || got != wantBase {
				t.Fatalf("main .fork after repair: %d, %v; want %d", got, err, wantBase)
			}
		})
	}
}

type birthSync struct {
	path  string
	nodes []string
}

// A birth without a first-segment commit used to leave its .fork files and
// its channel directories to a clean Close: power lost after the fork was
// acknowledged could drop them, which is how a channel came to start its own
// log at 1 under a base its .node recorded. Every .fork, its directory and
// the directory's parent must be on disk before the .node that makes the
// node exist.
func TestEveryBirthSyncsItsForkMarkersAndChannelDirectoriesBeforeItsNode(t *testing.T) {
	for _, birth := range []string{"fork", "stump"} {
		t.Run(birth, func(t *testing.T) {
			dir := t.TempDir()
			s := forkCacheStore(t, dir)
			defer s.Close()
			a, _ := s.SpawnUnderRoot()
			for range 3 {
				lt, err := s.Append(a, "main", 0, []byte(`"a"`), nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Append(a, "aux", lt, []byte(`"aux-a"`), nil); err != nil {
					t.Fatal(err)
				}
			}
			durableNow(t, s)

			var mu sync.Mutex
			var seen []birthSync
			record := func(p string) {
				nodes, _ := filepath.Glob(filepath.Join(dir, "main", "*", nodeMarkerName))
				mu.Lock()
				defer mu.Unlock()
				seen = append(seen, birthSync{filepath.Clean(p), nodes})
			}
			s.Trunks.testSyncFile = func(p string) error { record(p); return nil }
			stop := disk.ObserveDirSyncs(record)
			var key string
			switch birth {
			case "fork":
				c, err := s.ForkTail(a)
				if err != nil {
					t.Fatal(err)
				}
				key = s.head(c)
			case "stump":
				key = "loadout-stump"
				if err := s.CreateStump(key); err != nil {
					t.Fatal(err)
				}
			}
			stop()
			s.Trunks.testSyncFile = nil
			mu.Lock()
			got := slices.Clone(seen)
			mu.Unlock()

			mainDir := filepath.Join(dir, "main", fsName(key))
			node := filepath.Join(mainDir, nodeMarkerName)
			want := []string{filepath.Join(mainDir, ".fork"), mainDir, filepath.Join(dir, "main")}
			if birth == "fork" {
				auxDir := filepath.Join(dir, "aux", fsName(key))
				want = append(want, filepath.Join(auxDir, ".fork"), auxDir, filepath.Join(dir, "aux"))
			}
			for _, w := range want {
				if !slices.ContainsFunc(got, func(e birthSync) bool { return e.path == w && !slices.Contains(e.nodes, node) }) {
					t.Fatalf("the %s birth did not sync %s before its .node existed", birth, w)
				}
			}
			if left := s.forkCaches.peek(key); len(left) != 0 {
				t.Fatalf("the %s birth left %v for a clean Close to sync", birth, left)
			}
		})
	}
}
