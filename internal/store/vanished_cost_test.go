package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A fork asks this behind a study that failed, once for each: the time it
// takes on a store of Merlin's size stands in the log, no limit is set on it.
func TestAskingWhetherAFormIsGoneKnowsEveryNode(t *testing.T) {
	const nodes = 3000
	dir := t.TempDir()
	first, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range nodes {
		node := filepath.Join(dir, "ir", fmt.Sprintf("n%d", 100000+i))
		if err := os.MkdirAll(node, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(node, ".node"), []byte(fmt.Sprintf("from=\nkind=conversation\ntrunk=%032x\n", i)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	start := time.Now()
	gone, err := b.Vanished("@4b5ef352865dbdd0db4cc356b594afb1")
	t.Logf("asked over %d nodes in %v", nodes, time.Since(start))
	if err != nil || !gone {
		t.Fatalf("gone %v, %v", gone, err)
	}
	if gone, err := b.Vanished(fmt.Sprintf("%032x", nodes-1)); err != nil || gone {
		t.Fatalf("a node whose marker stands is gone: %v, %v", gone, err)
	}
}
