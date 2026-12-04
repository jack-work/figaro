package xwal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func forkWithAux(t *testing.T, dir string) (child, key string) {
	t.Helper()
	s := forkCacheStore(t, dir)
	a, _ := s.SpawnUnderRoot()
	for i := range 3 {
		lt, err := s.Append(a, "main", 0, []byte(`"a"`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(a, "aux", lt, fmt.Appendf(nil, `"parent-%d"`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	durableNow(t, s)
	c, err := s.ForkTail(a)
	if err != nil {
		t.Fatal(err)
	}
	key = s.head(c)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return c, key
}

// A channel whose .fork was lost but whose .node records an inherited base
// must read what it inherited and append after it. Read as its own, it
// would start a log at 1 that a later repair turns into a refusal.
func TestAChannelWithNoForkMarkerTakesItsNodesBaseOnOpen(t *testing.T) {
	dir := t.TempDir()
	c, key := forkWithAux(t, dir)
	auxDir := filepath.Join(dir, "aux", fsName(key))
	recorded, err := readForkBaseFile(auxDir)
	if err != nil || recorded <= 1 {
		t.Fatalf("setup: aux base %d (err %v), want an inherited base", recorded, err)
	}
	if err := os.Remove(filepath.Join(auxDir, ".fork")); err != nil {
		t.Fatal(err)
	}

	s := forkCacheStore(t, dir)
	defer s.Close()
	if got := auxRecords(t, s, c); len(got) != 3 || got[0] != `"parent-0"` {
		t.Fatalf("the child reads %v from aux, want its parent's three records", got)
	}
	lt, err := s.Append(c, "main", 0, []byte(`"c"`), nil)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := s.Append(c, "aux", lt, []byte(`"child"`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if idx != recorded {
		t.Fatalf("the child's first aux record landed at %d, want %d after the inherited prefix", idx, recorded)
	}
	if base, err := readForkBaseFile(auxDir); err != nil || base != recorded {
		t.Fatalf("the open left aux .fork base %d (err %v), want %d", base, err, recorded)
	}
}

// The shape found on the real store (node n3980, translations-v2/rou2-responses):
// a lost .fork, a channel that went on as its own log from 1 (785 records),
// then an open. Stamping .node's base over that log turned every later open
// into ErrAbsorbConflict. The channel's own log is what was written and read,
// so the restored marker owns it (base=1) and every record stays readable.
func TestALostForkMarkerOverAChannelsOwnLogKeepsTheOwnLog(t *testing.T) {
	const own = 785
	for _, open := range []string{"unclean", "clean"} {
		t.Run(open, func(t *testing.T) {
			dir := t.TempDir()
			c, key := forkWithAux(t, dir)
			auxDir := filepath.Join(dir, "aux", fsName(key))
			if err := writeForkMarker(auxDir, 1); err != nil {
				t.Fatal(err)
			}
			s := forkCacheStore(t, dir)
			for i := range own {
				lt, err := s.Append(c, "main", 0, []byte(`"c"`), nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Append(c, "aux", lt, fmt.Appendf(nil, `"own-%d"`, i), nil); err != nil {
					t.Fatal(err)
				}
			}
			durableNow(t, s)
			if err := os.Remove(filepath.Join(auxDir, ".fork")); err != nil {
				t.Fatal(err)
			}
			if open == "unclean" {
				if err := s.Abandon(); err != nil {
					t.Fatal(err)
				}
			} else if err := s.Close(); err != nil {
				t.Fatal(err)
			}

			s2 := forkCacheStore(t, dir)
			defer s2.Close()
			rs, err := s2.RecordsFrom(c, "aux", 0, 0)
			if errors.Is(err, ErrAbsorbConflict) {
				t.Fatalf("the open refused the channel: %v", err)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(rs) != own || string(rs[0].Payload) != `"own-0"` || string(rs[own-1].Payload) != fmt.Sprintf(`"own-%d"`, own-1) {
				t.Fatalf("the child reads %d aux records, want its own %d", len(rs), own)
			}
			if base, err := readForkBaseFile(auxDir); err != nil || base != 1 {
				t.Fatalf("aux .fork base %d (err %v), want 1: the channel owns its log", base, err)
			}
		})
	}
}
