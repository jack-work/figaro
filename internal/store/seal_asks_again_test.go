package store

import (
	"errors"
	"testing"
)

// Between the look-up of a form and its seal nothing of the form is queued, so
// an eviction finds it at rest and closes it. The seal then asks for the form
// again: a delete that gave up there left what it had sealed before alive and
// taking no write.
func TestASealRefusedByAFormClosedUnderItIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, b *XwalBackend, src string, closes *bool)
	}{
		{"a delete", func(t *testing.T, b *XwalBackend, src string, closes *bool) {
			child, _, err := b.CreateForm(src, setPatch(map[string]string{"brief": "child"}))
			if err != nil {
				t.Fatal(err)
			}
			*closes = true
			if err := b.Remove(src, true); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{src, child} {
				if _, here := b.store.trunks.Kind(id); here {
					t.Fatalf("%s is still here", id)
				}
			}
		}},
		{"a husk collected", func(t *testing.T, b *XwalBackend, src string, closes *bool) {
			w := newWatchers(t, b, 1)[0]
			if _, err := b.StudyForm(w, src, nil); err != nil {
				t.Fatal(err)
			}
			if err := b.Remove(src, false); err != nil {
				t.Fatal(err)
			}
			if _, err := b.DropForm(w, src); err != nil {
				t.Fatal(err)
			}
			if err := b.SettleDroppedStudy(w, src); err != nil {
				t.Fatal(err)
			}
			*closes = true
			if n := b.CollectHusks(); n != 1 {
				t.Fatalf("collected %d husks, want 1", n)
			}
		}},
		{"a default form collected", func(t *testing.T, b *XwalBackend, src string, closes *bool) {
			v, err := b.FormVersion(src)
			if err != nil {
				t.Fatal(err)
			}
			*closes = true
			if !b.collectUnstudiedAt(src, v) {
				t.Fatal("not collected")
			}
		}},
		{"a move", func(t *testing.T, b *XwalBackend, src string, closes *bool) {
			*closes = true
			if err := b.sealMoved(src, nil); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, src, _ := racingStudyDelete(t)
			closes, closed := false, 0
			b.formSealing = func(string) {
				if closes && closed < 2 {
					closed++
					b.EvictIdle(nil, 0)
				}
			}
			tc.run(t, b, src, &closes)
			if closed == 0 {
				t.Fatal("no form was closed under its seal")
			}
		})
	}
}

// A form that cannot be opened because the store closes or has no file handle
// left is not a damaged one. A damaged one is deleted without a seal.
func TestAFormTheStoreCannotOpenNowIsNotTakenForADamagedOne(t *testing.T) {
	b, src, _ := racingStudyDelete(t)
	b.dropForm(src)
	b.closed.Store(true)
	_, err := b.sealDeleted(src, false, 0)
	b.closed.Store(false)
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("a seal on a store that closes: %v, want ErrClosed", err)
	}
	if err := b.Remove(src, false); err != nil {
		t.Fatal(err)
	}
}

// A form that stays costs its forks nothing: they are refused under the bar,
// so a collector looks whether it is studied before it sets one.
func TestACollectorSetsNoBarOverAFormThatIsStudied(t *testing.T) {
	b, src, w := racingStudyDelete(t)
	if _, err := b.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	v, err := b.FormVersion(src)
	if err != nil {
		t.Fatal(err)
	}
	b.removeStage = func(id, stage string) { t.Errorf("%s of %s, which is studied", stage, id) }
	if b.collectUnstudiedAt(src, v) {
		t.Fatal("a studied form was collected")
	}
	b.removeStage = nil
	if _, err := b.DropForm(w, src); err != nil {
		t.Fatal(err)
	}
	if err := b.SettleDroppedStudy(w, src); err != nil {
		t.Fatal(err)
	}
	if !b.collectUnstudiedAt(src, v) {
		t.Fatal("the form nobody studies any more was not collected")
	}
}
