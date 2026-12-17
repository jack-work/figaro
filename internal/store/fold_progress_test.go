//go:build !windows

package store

import (
	"testing"

	"github.com/jack-work/figaro/internal/progress"
)

func TestTheLibrettoFoldMovesTheStartCounterForEveryRecordItReads(t *testing.T) {
	dir := t.TempDir()
	fx := buildLegacyStore(t, dir)
	records, stumps := legacyFixtureSize(t, fx)
	_, before := progress.Sample()
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	stage, after := progress.Sample()
	if moved := after - before; moved < int64(2*records+stumps) {
		t.Fatalf("the fold read %d IR records twice and %d librettos but moved the counter %d", records, stumps, moved)
	}
	if stage != "opening the store: reconciling folded studier sets" {
		t.Fatalf("the last stage named is %q", stage)
	}
}

func legacyFixtureSize(t *testing.T, fx legacyFixture) (records, stumps int) {
	t.Helper()
	b, err := openXwalBackend(fx.dir, legacySegment, false)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	x, err := b.store.openNode(fx.aria)
	if err != nil {
		t.Fatal(err)
	}
	first, last, _ := x.ChannelBounds(chanIR)
	x.Close()
	for _, st := range b.store.trunks.Stumps() {
		if _, ok := legacyLibrettoSource(st.Name); ok {
			stumps++
		}
	}
	return int(last - max(first, 1) + 1), stumps
}
