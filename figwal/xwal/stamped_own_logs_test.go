package xwal

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// The pre-guard repair stamped a channel's .fork with its node's inherited
// base over an own log that starts at 1, and every open since refuses it.
// The cleanup lists exactly those channels, refuses while a writer holds the
// store, writes nothing unless asked, and with apply leaves the own log
// readable.
func TestStampedOwnLogsListsAndUnstampsOnlyTheRefusingShape(t *testing.T) {
	const own = 5
	dir := t.TempDir()
	c, key := forkWithAux(t, dir)
	auxDir := filepath.Join(dir, "aux", fsName(key))
	stamped, err := readForkBaseFile(auxDir)
	if err != nil || stamped <= 1 {
		t.Fatalf("the fork inherits aux at base %d (err %v), want above 1", stamped, err)
	}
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
	healthy, err := s.ForkTail(c)
	if err != nil {
		t.Fatal(err)
	}
	hlt, err := s.Append(healthy, "main", 0, []byte(`"h"`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(healthy, "aux", hlt, []byte(`"healthy"`), nil); err != nil {
		t.Fatal(err)
	}
	durableNow(t, s)
	if _, err := StampedOwnLogs(dir, false); err == nil {
		t.Fatal("the cleanup ran while a writer held the store")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writeForkMarker(auxDir, stamped); err != nil {
		t.Fatal(err)
	}

	s = forkCacheStore(t, dir)
	if _, err := s.RecordsFrom(c, "aux", 0, 0); !errors.Is(err, ErrAbsorbConflict) {
		t.Fatalf("the stamped channel opened (err %v); the test does not build the refusing shape", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	found, err := StampedOwnLogs(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	want := StampedOwnLog{Node: key, Channel: "aux", Base: stamped, Recorded: stamped, Segments: 1}
	if len(found) != 1 || found[0] != want {
		t.Fatalf("dry run found %+v, want only %+v", found, want)
	}
	if base, _ := readForkBaseFile(auxDir); base != stamped {
		t.Fatalf("the dry run rewrote .fork to base %d", base)
	}

	fixed, err := StampedOwnLogs(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	want.Fixed = true
	if len(fixed) != 1 || fixed[0] != want {
		t.Fatalf("apply fixed %+v, want only %+v", fixed, want)
	}
	if again, err := StampedOwnLogs(dir, false); err != nil || len(again) != 0 {
		t.Fatalf("after apply the store still lists %+v (err %v)", again, err)
	}
	s = forkCacheStore(t, dir)
	defer s.Close()
	rs, err := s.RecordsFrom(c, "aux", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != own || string(rs[0].Payload) != `"own-0"` {
		t.Fatalf("after apply the channel reads %d records, want its own %d", len(rs), own)
	}
	hs, err := s.RecordsFrom(healthy, "aux", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != own+1 || string(hs[own].Payload) != `"healthy"` {
		t.Fatalf("the healthy fork reads %d aux records, want %d", len(hs), own+1)
	}
}
