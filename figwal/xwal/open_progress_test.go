package xwal

import (
	"os"
	"testing"
)

// A start that repairs a large unclean store reports progress per node, so a
// service manager watching for a stall sees the repair moving.
func TestAnUncleanOpenStepsOncePerNodeInEachRepair(t *testing.T) {
	dir := t.TempDir()
	opts := testStoreOptions()
	opts.Opaque = []string{"translations"}
	s, err := OpenStore(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	const trunks = 6
	for range trunks {
		tr, err := s.SpawnUnderRoot()
		if err != nil {
			t.Fatal(err)
		}
		lt, err := s.Append(tr, "ir", 0, []byte(`{"turn":1}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(tr, "translations", lt, []byte(`wire`), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	steps := 0
	opts.Progress = func() { steps++ }
	clean, err := OpenStore(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := clean.Close(); err != nil {
		t.Fatal(err)
	}
	if steps != 0 {
		t.Fatalf("a clean open counted %d repair steps", steps)
	}

	if err := os.WriteFile(uncleanPath(dir), []byte("open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if !s2.OpenedUnclean() {
		t.Fatal("the store did not open unclean")
	}
	if steps < 2*trunks {
		t.Fatalf("%d steps over %d nodes; want one per node in each repair", steps, trunks)
	}
}
