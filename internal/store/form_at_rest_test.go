package store

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

// busySource is a studied form whose present fsync is held, and whose writer
// waits for it in the middle of a batch.
type busySource struct {
	t       *testing.T
	b       *XwalBackend
	src     string
	form    *Form
	held    *heldFsync
	answers []chan error
	want    []string
}

func newBusySource(t *testing.T, lines int) *busySource {
	t.Helper()
	b, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	s := &busySource{t: t, b: b, src: newBoardForm(t, b), held: &heldFsync{gate: make(chan error), began: make(chan struct{}, 8)}}
	b.dropForm(s.src)
	b.wrapPresent = func(p *presentFile) PresentStore {
		if p.path != b.presentPath(s.src) || s.held.presentFile != nil {
			return p
		}
		s.held.presentFile = p
		return s.held
	}
	if s.form, err = b.form(s.src); err != nil {
		t.Fatal(err)
	}
	for range lines {
		s.register()
		s.answered()
	}
	s.held.hold.Store(true)
	return s
}

func (s *busySource) register() string {
	id := fmt.Sprintf("%032x", len(s.want)+1)
	s.want = append(s.want, id)
	s.ask(func() error { _, err := s.b.retainStudy(s.src, id, 1); return err })
	return id
}

func (s *busySource) ask(write func() error) {
	answer := make(chan error, 1)
	s.answers = append(s.answers, answer)
	go func() { answer <- write() }()
}

func (s *busySource) answered() {
	s.t.Helper()
	for _, answer := range s.answers {
		select {
		case err := <-answer:
			if err != nil {
				s.t.Fatalf("a write to the source: %v", err)
			}
		case <-time.After(10 * time.Second):
			s.t.Fatal("a write to the source was never answered")
		}
	}
	s.answers = nil
}

func (s *busySource) inFlight() {
	s.t.Helper()
	select {
	case <-s.held.began:
	case <-time.After(10 * time.Second):
		s.t.Fatal("no present fsync began")
	}
}

// inOneBatch queues the writes behind a batch it holds, so that the worker
// takes them together.
func (s *busySource) inOneBatch(writes ...FormWrite) {
	s.t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	if _, err := s.form.SubmitWrite(FormWrite{Decide: func(_, _ form.Snapshot) (form.Patch, form.Patch, error) {
		close(entered)
		<-release
		return form.Patch{}, form.Patch{}, errors.New("only here to hold the worker")
	}}); err != nil {
		s.t.Fatal(err)
	}
	<-entered
	for _, w := range writes {
		ticket, err := s.form.SubmitWrite(w)
		if err != nil {
			s.t.Fatal(err)
		}
		s.ask(func() error { _, err := s.form.AwaitWrite(s.t.Context(), ticket); return err })
	}
	close(release)
}

func (s *busySource) stays(what string) {
	s.t.Helper()
	s.b.mu.Lock()
	f := s.b.forms[s.src]
	s.b.mu.Unlock()
	if f != s.form || f.closed.Load() {
		s.t.Fatalf("%s closed a form with work left", what)
	}
}

func (s *busySource) land() {
	s.t.Helper()
	s.held.hold.Store(false)
	select {
	case s.held.gate <- nil:
	case <-time.After(10 * time.Second):
		s.t.Fatal("no present fsync was waiting")
	}
	s.answered()
}

// evicted sweeps until the form is out: a write is answered a moment before
// its batch counts as drained.
func (s *busySource) evicted() {
	s.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		s.b.EvictIdle(nil, 0)
		s.b.mu.Lock()
		f := s.b.forms[s.src]
		s.b.mu.Unlock()
		if f == nil {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatal("a form at rest was never evicted")
		}
	}
}

func (s *busySource) keepsEveryAnswer() {
	s.t.Helper()
	ix, err := s.b.StudyIndexOf(s.src)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, id := range s.want {
		if _, held := ix.Studiers[id]; !held {
			s.t.Fatalf("the register of %s was answered and is gone; %d of %d are held", id, len(ix.Studiers), len(s.want))
		}
	}
}

// A form closed with a batch left would go on writing its sidecar beside the
// form opened after it, and one of two answered registers would be lost.
func TestAnEvictionLeavesAFormWithWorkLeft(t *testing.T) {
	cases := []struct {
		name  string
		lines int
		folds bool
		more  func(s *busySource)
	}{
		{name: "a line in flight", more: func(*busySource) {}},
		{name: "a fold behind a line in flight", lines: presentCompactEvery - 2, folds: true,
			more: func(s *busySource) { s.register() }},
		{name: "a patch and a register in one batch behind a line in flight", more: func(s *busySource) {
			id := fmt.Sprintf("%032x", 0xabc)
			s.want = append(s.want, id)
			var added bool
			s.inOneBatch(FormWrite{Patch: setPatch(map[string]string{"brief": "changed"})}, FormWrite{Decide: registerDecision(id, 1, &added)})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newBusySource(t, tc.lines)
			quiet := newBoardForm(t, s.b)
			if _, err := s.b.form(quiet); err != nil {
				t.Fatal(err)
			}
			s.register()
			s.inFlight()
			tc.more(s)
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
				s.b.EvictIdle(nil, 0)
				s.stays("an eviction")
				s.b.mu.Lock()
				_, resident := s.b.forms[quiet]
				s.b.mu.Unlock()
				if !resident {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("a busy form kept the sweep from evicting another")
				}
			}
			s.register()
			if _, err := os.Stat(s.b.presentPath(s.src)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the sidecar was folded before the fsync landed (%v)", err)
			}
			s.land()
			if _, err := os.Stat(s.b.presentPath(s.src)); (err == nil) != tc.folds {
				t.Fatalf("after the fsync landed the sidecar has a snapshot %v, want %v", err == nil, tc.folds)
			}
			s.evicted()
			s.keepsEveryAnswer()
			s.register()
			s.answered()
			s.b.dropForm(s.src)
			s.keepsEveryAnswer()
		})
	}
}

// After a quarantine release the steps of the open run on the live store, and
// a form they open for a moment may be a form somebody else writes.
func TestAFormOpenedBrieflyStaysWhileAWriteOfAnotherLands(t *testing.T) {
	s := newBusySource(t, 0)
	s.b.dropForm(s.src)
	s.held.presentFile = nil
	f, release, err := s.b.openFormBriefly(s.src)
	if err != nil {
		t.Fatal(err)
	}
	s.form = f
	s.register()
	s.inFlight()
	release()
	s.stays("a form opened for a moment")
	s.land()
	s.evicted()
	s.keepsEveryAnswer()
}

func TestABuriedHuskKeepsItsFormWhileADropLands(t *testing.T) {
	s := newBusySource(t, 0)
	w := newWatchers(t, s.b, 1)[0]
	s.held.hold.Store(false)
	if _, err := s.b.StudyForm(w, s.src, nil); err != nil {
		t.Fatal(err)
	}
	if husk, err := s.b.sealDeleted(s.src, false, 0); err != nil || !husk {
		t.Fatalf("sealed husk %v, err %v", husk, err)
	}
	s.held.hold.Store(true)
	s.ask(func() error { _, err := s.b.DropForm(w, s.src); return err })
	s.inFlight()
	s.b.buryAsHusk(s.src)
	s.stays("a burial as a husk")
	s.land()
	if !s.b.IsHusk(s.src) {
		t.Fatal("the studied form is not a husk")
	}
	s.evicted()
	ix, err := s.b.StudyIndexOf(s.src)
	if err != nil {
		t.Fatal(err)
	}
	if e, held := ix.Studiers[bare(w)]; !held || !e.Dropped {
		t.Fatalf("the drop was answered and the reopened husk holds %+v", ix.Studiers)
	}
}

func TestAQuarantineReleaseRefusesABusyFormBeforeItCuts(t *testing.T) {
	s := newBusySource(t, 0)
	s.register()
	s.inFlight()
	if _, err := s.b.ReleaseQuarantine(s.src, "", 1, true); !errors.Is(err, ErrFormBusy) {
		t.Fatalf("a release on a busy form: %v, want ErrFormBusy", err)
	}
	s.stays("a refused release")
	s.land()
	s.b.dropForm(s.src)
	s.keepsEveryAnswer()
}

func TestAFormClosedAtRestTakesNothingMore(t *testing.T) {
	f := NewMemForm()
	if _, err := f.Apply(setPatch(map[string]string{"a": "1"}), 0); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); !f.CloseAtRest(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("an idle form never came to rest")
		}
	}
	if _, err := f.Apply(setPatch(map[string]string{"a": "2"}), 0); !errors.Is(err, ErrFormClosed) {
		t.Fatalf("a write after the close: %v, want ErrFormClosed", err)
	}
	if v := f.Read().Snapshot.Lookup("a"); v == nil || *v != "1" {
		t.Fatal("the closed form does not read as it was")
	}
}
