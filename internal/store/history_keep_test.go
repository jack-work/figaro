package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

func setRetentionKeep(t *testing.T, b *XwalBackend, id, keep string) {
	t.Helper()
	raw, _ := json.Marshal(keep)
	if _, err := b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{KeyRetentionKeep: raw}, nil)); err != nil {
		t.Fatal(err)
	}
}

func retainAt(t *testing.T, b *XwalBackend, now time.Time) []FormRetention {
	t.Helper()
	prev := retentionClock
	retentionClock = func() time.Time { return now }
	defer func() { retentionClock = prev }()
	out, err := b.RetainForms(context.Background(), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestShortHistoryKeepsEveryRecordInsideItsWindow(t *testing.T) {
	checkpointEvery(t, 0, 5)
	b, err := NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := newBoardForm(t, b)
	setHistoryShort(t, b, id)
	patchBoard(t, b, id, 0, 400)
	settleCheckpoints(t, b, id)
	f, _ := b.form(id)
	snap, head := f.Snapshot()
	if LowestMark(MarksOf(snap)) <= 1 {
		t.Fatal("no mark above the first record; the case proves nothing")
	}

	if out := retainAt(t, b, time.Now()); len(out) != 0 {
		t.Fatalf("records younger than the 30-day default were dropped: %+v", out)
	}
	page, err := b.FormLog(id, FormLogQuery{})
	if err != nil || page.Floor != 1 {
		t.Fatalf("floor %d, %v", page.Floor, err)
	}

	out := retainAt(t, b, time.Now().Add(ShortHistoryKeep+time.Hour))
	if len(out) != 1 || out[0].Dropped == 0 {
		t.Fatalf("past the window, nothing dropped: %+v", out)
	}
	b.dropForm(id)
	page, err = b.FormLog(id, FormLogQuery{})
	if err != nil || page.Floor <= 1 || page.Head != head {
		t.Fatalf("past the window: floor %d head %d, %v", page.Floor, page.Head, err)
	}
}

func TestHistoryKeepHoldsRecordsTheMarksWouldDrop(t *testing.T) {
	checkpointEvery(t, 0, 5)
	b, err := NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := newBoardForm(t, b)
	setHistoryShort(t, b, id)
	setRetentionKeep(t, b, id, "1h")
	patchBoard(t, b, id, 0, 200)
	time.Sleep(5 * time.Millisecond)
	split := time.Now()
	time.Sleep(5 * time.Millisecond)
	f, _ := b.form(id)
	_, before := f.Snapshot()
	patchBoard(t, b, id, 200, 200)
	settleCheckpoints(t, b, id)
	snap, _ := f.Snapshot()
	low := LowestMark(MarksOf(snap))
	if low <= before+1 {
		t.Fatalf("lowest mark %d is not above the window's first record %d; the case proves nothing", low, before+1)
	}

	retainAt(t, b, split.Add(time.Hour))
	b.dropForm(id)
	page, err := b.FormLog(id, FormLogQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Floor > before+1 {
		t.Fatalf("floor %d: records inside the window (from v%d) were dropped", page.Floor, before+1)
	}
	if page.Floor == 1 {
		t.Fatal("records older than the window all survived; the sweep dropped nothing")
	}
}
