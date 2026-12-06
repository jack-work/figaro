package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

func setHistory(t *testing.T, b *XwalBackend, id, value string) {
	t.Helper()
	raw, _ := json.Marshal(value)
	if _, err := b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{KeyHistory: raw}, nil)); err != nil {
		t.Fatal(err)
	}
}

func retainAndReopen(t *testing.T, b *XwalBackend, id string) *Form {
	t.Helper()
	if _, err := b.RetainForms(context.Background(), false, 0); err != nil {
		t.Fatal(err)
	}
	b.dropForm(id)
	f, err := b.form(id)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestEveryHistoryPolicyKeepsWhatAStudierStillNeeds(t *testing.T) {
	for _, policy := range []string{"", HistoryShort, form.HistoryStudied, "last:10"} {
		t.Run("history="+policy, func(t *testing.T) {
			checkpointEvery(t, 0, 5)
			b, err := NewXwalBackend(t.TempDir(), 64<<10)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			id := newBoardForm(t, b)
			if policy != "" {
				setHistory(t, b, id, policy)
			}
			patchBoard(t, b, id, 0, 50)
			w := newWatchers(t, b, 1)[0]
			if _, err := b.StudyForm(w, id, nil); err != nil {
				t.Fatal(err)
			}
			start, _ := startOf(b, id, w)
			patchBoard(t, b, id, 50, 400)
			settleCheckpoints(t, b, id)
			f := retainAndReopen(t, b, id)
			_, head := f.Snapshot()
			if _, err := f.StateAt(start); err != nil {
				t.Fatalf("the studier's start %d no longer reads: %v", start, err)
			}
			if _, err := f.PatchesBetween(start, head); err != nil {
				t.Fatalf("the studier's windows after %d no longer read: %v", start, err)
			}
			if _, err := b.DropForm(w, id); err != nil {
				t.Fatal(err)
			}
			if err := b.SettleDroppedStudy(w, id); err != nil {
				t.Fatal(err)
			}
			prev := retentionClock
			retentionClock = func() time.Time { return time.Now().Add(ShortHistoryKeep + time.Hour) }
			defer func() { retentionClock = prev }()
			f = retainAndReopen(t, b, id)
			if _, err := f.PatchesBetween(start, head); !errors.Is(err, ErrBelowFloor) {
				t.Fatalf("with no studier left the history from %d stayed: %v", start, err)
			}
		})
	}
}

func TestFullHistoryKeepsEverything(t *testing.T) {
	checkpointEvery(t, 0, 5)
	b, err := NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := newBoardForm(t, b)
	setHistory(t, b, id, form.HistoryFull)
	patchBoard(t, b, id, 0, 400)
	settleCheckpoints(t, b, id)
	f := retainAndReopen(t, b, id)
	_, head := f.Snapshot()
	if _, err := f.PatchesBetween(0, head); err != nil {
		t.Fatalf("full history lost records: %v", err)
	}
}

func TestHistoryRefusesAnUnknownPolicy(t *testing.T) {
	for _, bad := range []string{"last:0", "last:x", "forever"} {
		if _, err := form.ParseHistory(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
