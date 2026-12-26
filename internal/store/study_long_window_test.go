package store

import (
	"encoding/json"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

type longConversion struct {
	patches, perPatch int
	allocs            uint64
	took              time.Duration
}

func convertLongWindow(t *testing.T, patches, perPatch int) longConversion {
	t.Helper()
	b, err := NewXwalBackend(t.TempDir(), legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	aria := newWatchers(t, b, 1)[0]
	source, _, err := b.CreateForm("", setPatch(map[string]string{"brief": "b"}))
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyLibretto(t, b, source)
	from, _ := librettoState(t, b, source)
	stampLegacy(t, b, aria, map[string]uint64{legacyCursorPrefix + source: from})
	lib, err := OpenForm(&stumpFormLog{store: b.store, stump: legacyLibrettoPrefix + trimSigil(source)})
	if err != nil {
		t.Fatal(err)
	}
	for i := range patches {
		set := map[string]json.RawMessage{legacyLibrettoAtKey: json.RawMessage(fmt.Sprint(i + 10))}
		for j := range perPatch {
			set[fmt.Sprintf("comment_%d.k%d", i, j)] = json.RawMessage(`"said"`)
		}
		if _, _, err := lib.ApplyEffectPrivileged(form.Build(form.Snapshot{}, set, nil), 0); err != nil {
			t.Fatal(err)
		}
	}
	lib.Close()
	upTo, _ := librettoState(t, b, source)
	stampLegacy(t, b, aria, map[string]uint64{legacyCursorPrefix + source: upTo})

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	if _, err := b.materializeLegacyAria(aria); err != nil {
		t.Fatal(err)
	}
	c := longConversion{patches: patches, perPatch: perPatch, took: time.Since(start)}
	runtime.ReadMemStats(&after)
	c.allocs = after.Mallocs - before.Mallocs
	b.closeLegacyReaders()

	log, err := b.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	rows := log.Read()
	if len(rows) != 2 {
		t.Fatalf("%d study rows for two stamped records", len(rows))
	}
	row, err := DecodeStudyRow(rows[1].Payload[0])
	if err != nil || len(row.Deltas) < patches*perPatch {
		t.Fatalf("the long window's row holds %d keys, %d were written: %v", len(row.Deltas), patches*perPatch, err)
	}
	return c
}

func (c longConversion) perEntry() uint64 { return c.allocs / uint64(c.patches*c.perPatch) }

// Allocations stand for the keys looked at, as in formdelta's
// TestTheRowOfALongSleepCostsItsEntries: the conversion folds a window with
// the same code, once for each stamped record of every figaro.
func TestTheConversionOfALongWindowCostsItsEntries(t *testing.T) {
	const allocsPerEntry = 500
	for _, c := range []longConversion{convertLongWindow(t, 4300, 2), convertLongWindow(t, 8600, 2), convertLongWindow(t, 3000, 5)} {
		t.Logf("%d patches over %d keys: converted in %v, %d allocations, %d for each entry", c.patches, c.patches*c.perPatch, c.took, c.allocs, c.perEntry())
		if c.perEntry() > allocsPerEntry {
			t.Errorf("%d patches over %d keys: %d allocations for each entry", c.patches, c.patches*c.perPatch, c.perEntry())
		}
	}
}
