package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/actor"
	"github.com/jack-work/figaro/internal/formguard"
)

// heldFsync holds every present fsync the writer hands off until the test
// releases or fails it, and records what a crash at any moment would keep.
type heldFsync struct {
	*presentFile
	hold         atomic.Bool
	gate         chan error
	began        chan struct{}
	flying       atomic.Int32
	maxFlying    atomic.Int32
	durableSize  atomic.Int64
	commitFlying atomic.Bool
}

func (h *heldFsync) Sync() func() error {
	sync := h.presentFile.Sync()
	size := h.presentFile.validLen
	return func() error {
		n := h.flying.Add(1)
		for m := h.maxFlying.Load(); n > m && !h.maxFlying.CompareAndSwap(m, n); m = h.maxFlying.Load() {
		}
		defer h.flying.Add(-1)
		var err error
		if h.hold.Load() {
			h.began <- struct{}{}
			err = <-h.gate
		}
		if err == nil {
			err = sync()
		}
		if err == nil {
			h.durableSize.Store(size)
		}
		return err
	}
}

func (h *heldFsync) Commit(version uint64) error {
	if h.flying.Load() > 0 {
		h.commitFlying.Store(true)
	}
	err := h.presentFile.Commit(version)
	if err == nil {
		h.durableSize.Store(h.presentFile.validLen)
	}
	return err
}

type cutLog struct {
	*MemFormLog
	ps           PresentStore
	fsync        *heldFsync
	synced       atomic.Uint64
	hold         atomic.Bool
	early        atomic.Bool
	gate         chan struct{}
	syncing      chan struct{}
	duringFlight atomic.Bool
}

func (l *cutLog) PresentStore() PresentStore { return l.ps }

func (l *cutLog) SyncThrough(index uint64) error {
	if l.fsync != nil && l.fsync.flying.Load() > 0 && l.fsync.hold.Load() {
		l.duringFlight.Store(true)
	}
	select {
	case l.syncing <- struct{}{}:
	default:
	}
	if l.early.Load() {
		return nil
	}
	if l.hold.Load() {
		<-l.gate
	}
	l.synced.Store(max(l.synced.Load(), index))
	return l.MemFormLog.SyncThrough(index)
}

type flightRig struct {
	t     *testing.T
	path  string
	mem   *MemFormLog
	fsync *heldFsync
	log   *cutLog
	f     *Form
}

func newFlightRig(t *testing.T) *flightRig {
	r := &flightRig{t: t, path: filepath.Join(t.TempDir(), "_studiers", "abc.json"), mem: &MemFormLog{}}
	r.log = &cutLog{MemFormLog: r.mem, gate: make(chan struct{}), syncing: make(chan struct{}, 64)}
	r.fsync = &heldFsync{presentFile: &presentFile{path: r.path}, gate: make(chan error), began: make(chan struct{}, 8)}
	r.log.ps, r.log.fsync = r.fsync, r.fsync
	f, err := OpenForm(r.log)
	if err != nil {
		t.Fatal(err)
	}
	r.f = f
	t.Cleanup(func() {
		r.fsync.hold.Store(false)
		r.log.hold.Store(false)
		for {
			select {
			case r.fsync.gate <- nil:
				continue
			case r.log.gate <- struct{}{}:
				continue
			default:
			}
			break
		}
		r.f.Close()
	})
	return r
}

func (r *flightRig) submit(w FormWrite) Ticket {
	r.t.Helper()
	tk, err := r.f.SubmitWrite(w)
	if err != nil {
		r.t.Fatal(err)
	}
	return tk
}

func (r *flightRig) register(key string) Ticket {
	return r.submit(FormWrite{Present: presentPatch(map[string]string{key: `{"from":1}`})})
}

func (r *flightRig) patch(key, value string) Ticket {
	return r.submit(FormWrite{Patch: presentPatch(map[string]string{key: value})})
}

func (r *flightRig) await(tk Ticket) error {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := r.f.AwaitWrite(ctx, tk)
	if errors.Is(err, context.DeadlineExceeded) {
		r.t.Fatal("a write was never answered")
	}
	return err
}

func (r *flightRig) awaitOK(tk Ticket) {
	r.t.Helper()
	if err := r.await(tk); err != nil {
		r.t.Fatal(err)
	}
}

func (r *flightRig) flightBegan() {
	r.t.Helper()
	select {
	case <-r.fsync.began:
	case <-time.After(10 * time.Second):
		r.t.Fatal("no present fsync began")
	}
}

func (r *flightRig) release(err error) {
	r.t.Helper()
	select {
	case r.fsync.gate <- err:
	case <-time.After(10 * time.Second):
		r.t.Fatal("no present fsync was waiting")
	}
}

func (r *flightRig) unanswered(tk Ticket, what string) {
	r.t.Helper()
	time.Sleep(50 * time.Millisecond)
	if tk.w.done.Load() {
		r.t.Fatalf("%s was answered before the present line it was judged on was durable", what)
	}
}

// cut keeps what a crash at this moment would: the channel through its last
// sync and the present log through its last fsync. It quiesces the form first.
func (r *flightRig) cut() *Form {
	r.t.Helper()
	synced, size := r.log.synced.Load(), r.fsync.durableSize.Load()
	r.fsync.hold.Store(false)
	r.log.hold.Store(false)
	for done := false; !done; {
		select {
		case r.fsync.gate <- nil:
		case r.log.gate <- struct{}{}:
		case <-time.After(100 * time.Millisecond):
			done = true
		}
	}
	r.f.CloseAndSettle()
	if top := r.mem.load().live.top(); synced < top {
		if err := r.mem.DiscardFrom(synced + 1); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := os.Truncate(r.fsync.logPath(), size); err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	return r.reopen()
}

func (r *flightRig) reopen() *Form {
	r.t.Helper()
	log := &keptMemLog{MemFormLog: r.mem, ps: &presentFile{path: r.path}}
	f, err := OpenForm(log)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(f.Close)
	return f
}

func holds(snap form.Snapshot, key string) bool {
	_, ok := snap.Get(key)
	return ok
}

func TestAPresentFsyncLeavesTheWritersPath(t *testing.T) {
	rows := []struct {
		name string
		run  func(t *testing.T, r *flightRig)
	}{
		{"r1 a register's line unsynced while a later patch is synced and answered: a cut drops the line, keeps the patch, and the register was never answered", func(t *testing.T, r *flightRig) {
			r.fsync.hold.Store(true)
			reg := r.register("studier.a")
			r.flightBegan()
			r.awaitOK(r.patch("name", `"x"`))
			r.unanswered(reg, "the register")
			after := r.cut()
			if present, _ := after.Present(); holds(present, "studier.a") {
				t.Fatal("the unsynced register survived the cut")
			}
			if snap, _ := after.Snapshot(); !holds(snap, "name") {
				t.Fatal("the answered patch was lost")
			}
		}},
		{"r2 a register durable and answered, the next patch unsynced: a cut keeps the register, loses the patch", func(t *testing.T, r *flightRig) {
			r.awaitOK(r.register("studier.a"))
			r.log.hold.Store(true)
			p := r.patch("name", `"x"`)
			<-r.log.syncing
			r.unanswered(p, "the patch")
			after := r.cut()
			if present, _ := after.Present(); !holds(present, "studier.a") {
				t.Fatal("the answered register was lost")
			}
			if snap, _ := after.Snapshot(); holds(snap, "name") {
				t.Fatal("the unsynced patch survived the cut")
			}
		}},
		{"r3 a record judged on an unsynced register waits for its fsync before the channel sync", func(t *testing.T, r *flightRig) {
			r.fsync.hold.Store(true)
			reg := r.register("studier.a")
			r.flightBegan()
			judged := make(chan struct{}, 1)
			seal := r.submit(FormWrite{Decide: func(_, present form.Snapshot) (form.Patch, form.Patch, error) {
				judged <- struct{}{}
				if !holds(present, "studier.a") {
					return form.Patch{}, form.Patch{}, errors.New("judged without the register")
				}
				return presentPatch(map[string]string{"sealed": "true"}), form.Patch{}, nil
			}})
			<-judged
			select {
			case <-r.log.syncing:
			case <-time.After(200 * time.Millisecond):
			}
			if r.log.duringFlight.Load() {
				t.Fatal("the record's channel sync ran while the present line it was judged on was unsynced")
			}
			r.unanswered(seal, "the seal")
			r.release(nil)
			r.awaitOK(reg)
			r.awaitOK(seal)
		}},
		{"r4 a write judged 'already held' on an unsynced line is not answered before that line", func(t *testing.T, r *flightRig) {
			r.fsync.hold.Store(true)
			reg := r.register("studier.a")
			r.flightBegan()
			again := r.submit(FormWrite{Decide: func(_, present form.Snapshot) (form.Patch, form.Patch, error) {
				if holds(present, "studier.a") {
					return form.Patch{}, form.Patch{}, nil
				}
				return form.Patch{}, presentPatch(map[string]string{"studier.a": `{"from":1}`}), nil
			}})
			guarded := r.submit(FormWrite{Present: presentPatch(map[string]string{"x": "1"}), Guards: []formguard.Guard{{Key: "studier.a", Present: true, Absent: true}}})
			r.unanswered(reg, "the register")
			r.unanswered(again, "the already-held register")
			r.unanswered(guarded, "the guard refused on the unsynced line")
			r.release(nil)
			r.awaitOK(reg)
			r.awaitOK(again)
			if err := r.await(guarded); !errors.Is(err, formguard.ErrGuard) {
				t.Fatalf("guarded write: %v, want ErrGuard", err)
			}
		}},
		{"r5 a failed present fsync rejects its write and every later present write, rolls the head back, spares answered patches, and the next line follows the good ones", func(t *testing.T, r *flightRig) {
			r.awaitOK(r.register("studier.kept"))
			r.fsync.hold.Store(true)
			first := r.register("studier.a")
			r.flightBegan()
			r.awaitOK(r.patch("name", `"x"`))
			second := r.register("studier.b")
			r.unanswered(second, "the register behind the held fsync")
			r.release(errors.New("EIO"))
			for _, tk := range []Ticket{first, second} {
				if err := r.await(tk); !errors.Is(err, ErrFormUnavailable) {
					t.Fatalf("a present write behind the failed fsync: %v, want ErrFormUnavailable", err)
				}
			}
			for _, view := range []func() (form.Snapshot, uint64){r.f.Present, r.f.HeadPresent} {
				if present, _ := view(); holds(present, "studier.a") || holds(present, "studier.b") || !holds(present, "studier.kept") {
					t.Fatal("a view kept a rejected line or lost a durable one")
				}
			}
			r.fsync.hold.Store(false)
			r.awaitOK(r.register("studier.c"))
			if got := r.fsync.maxFlying.Load(); got != 1 {
				t.Fatalf("%d present fsyncs were in flight at once, want 1", got)
			}
			after := r.cut()
			present, _ := after.Present()
			if holds(present, "studier.a") || holds(present, "studier.b") || !holds(present, "studier.kept") || !holds(present, "studier.c") {
				t.Fatalf("reopened present state: rejected lines kept or good ones lost")
			}
			if snap, _ := after.Snapshot(); !holds(snap, "name") {
				t.Fatal("the answered patch was lost")
			}
		}},
		{"r6 a fold into the snapshot waits for the fsync in flight", func(t *testing.T, r *flightRig) {
			for i := 1; i < presentCompactEvery-1; i++ {
				r.awaitOK(r.register(studierKey(string(rune('a'+i%26)) + string(rune('a'+i/26)))))
			}
			r.fsync.hold.Store(true)
			last := r.register("studier.last")
			r.flightBegan()
			fold := r.register("studier.fold")
			r.unanswered(fold, "the fold")
			r.release(nil)
			r.awaitOK(last)
			r.awaitOK(fold)
			if r.fsync.commitFlying.Load() {
				t.Fatal("the fold was written while a present fsync was in flight")
			}
			if present, _ := r.cut().Present(); !holds(present, "studier.last") || !holds(present, "studier.fold") {
				t.Fatal("the folded state lost a line")
			}
		}},
		{"r7 CloseAndSettle answers a present fsync in flight", func(t *testing.T, r *flightRig) {
			r.fsync.hold.Store(true)
			reg := r.register("studier.a")
			r.flightBegan()
			settled := make(chan struct{})
			go func() { r.f.CloseAndSettle(); close(settled) }()
			select {
			case <-settled:
				t.Fatal("CloseAndSettle returned with a present fsync in flight")
			case <-time.After(100 * time.Millisecond):
			}
			r.release(nil)
			<-settled
			if !reg.w.done.Load() || reg.w.result.err != nil {
				t.Fatalf("the register was not answered by the settle (done %v, err %v)", reg.w.done.Load(), reg.w.result.err)
			}
		}},
		{"r10 a patch and a register in one batch, answered before the channel's sync has landed, then a register alone: a cut keeps both registers and loses the patch", func(t *testing.T, r *flightRig) {
			r.log.early.Store(true)
			entered, release := make(chan struct{}), make(chan struct{})
			held := r.submit(FormWrite{Decide: func(_, _ form.Snapshot) (form.Patch, form.Patch, error) {
				close(entered)
				<-release
				return form.Patch{}, form.Patch{}, nil
			}})
			<-entered
			patch, first := r.patch("name", `"x"`), r.register("studier.a")
			close(release)
			r.awaitOK(held)
			r.awaitOK(patch)
			r.awaitOK(first)
			r.awaitOK(r.register("studier.b"))
			after := r.cut()
			if present, _ := after.Present(); !holds(present, "studier.a") || !holds(present, "studier.b") {
				t.Fatalf("answered registers after the cut: a %v, b %v, want both", holds(present, "studier.a"), holds(present, "studier.b"))
			}
			if snap, _ := after.Snapshot(); holds(snap, "name") {
				t.Fatal("the patch survived a channel that never synced it: the row does not cut")
			}
		}},
		{"r8 Present never shows an unsynced line; the head does", func(t *testing.T, r *flightRig) {
			r.fsync.hold.Store(true)
			reg := r.register("studier.a")
			r.flightBegan()
			r.awaitOK(r.patch("name", `"x"`))
			if present, _ := r.f.Present(); holds(present, "studier.a") {
				t.Fatal("Present showed a line not yet fsynced")
			}
			if head, _ := r.f.HeadPresent(); !holds(head, "studier.a") {
				t.Fatal("the head did not show the line the writer judges on")
			}
			r.release(nil)
			r.awaitOK(reg)
			if present, _ := r.f.Present(); !holds(present, "studier.a") {
				t.Fatal("Present did not move when the line became durable")
			}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) { row.run(t, newFlightRig(t)) })
	}
}

// r9: a register whose line is unsynced already keeps the source's history.
// The retention floor reads the head, so a checkpoint inside the window
// cannot trim the patches the studier will read from its From.
func TestAStudyInFlightHoldsTheRetentionFloor(t *testing.T) {
	checkpointEvery(t, 64, 2)
	b, err := NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	f := newBoardForm(t, b)
	setRetention(t, b, f, RetentionMarks)
	patchBoard(t, b, f, 0, 20)
	settleCheckpoints(t, b, f)
	src, err := b.form(f)
	if err != nil {
		t.Fatal(err)
	}
	from := src.Read().Version
	studier := newWatchers(t, b, 1)[0]
	b.dropForm(f)
	held := &heldFsync{gate: make(chan error), began: make(chan struct{}, 8)}
	held.hold.Store(true)
	b.wrapPresent = func(p *presentFile) PresentStore {
		if p.path != b.presentPath(f) {
			return p
		}
		held.presentFile = p
		return held
	}
	t.Cleanup(func() { b.wrapPresent = nil })
	registered := make(chan error, 1)
	go func() {
		_, err := b.retainStudy(f, studier, from)
		registered <- err
	}()
	select {
	case <-held.began:
	case <-time.After(10 * time.Second):
		t.Fatal("the register's fsync never began")
	}
	patchBoard(t, b, f, 20, 200)
	settleCheckpoints(t, b, f)
	if snap, err := b.FormState(f); err != nil || LowestMark(MarksOf(snap)) <= from {
		t.Fatalf("the marks alone keep the history from %d (%v): the row would not see the studier's floor", from, err)
	}
	cutWithoutReconcile(t, b, f)
	select {
	case err := <-registered:
		t.Fatalf("the register was answered before its line was durable (%v)", err)
	default:
	}
	held.hold.Store(false)
	held.gate <- nil
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	ix, err := b.StudyIndexOf(f)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := ix.Studiers[bare(studier)]; !ok || e.From != from {
		t.Fatalf("the answered register is not in the durable index at %d: %+v", from, ix.Studiers)
	}
	requireReadableFrom(t, b, f, from)
}

// A drop of a told studier after the move's seal writes no line: the sidecar
// goes with the form, so no fsync is in flight when it is unlinked.
func TestADropAfterAMovesSealStartsNoFsyncAndLeavesNoSidecar(t *testing.T) {
	b := moveBackend(t)
	a, _, w := movingPair(t, b)
	c, token := exportedForMove(t, b, a)
	b.dropForm(a)
	held := &heldFsync{gate: make(chan error), began: make(chan struct{}, 8)}
	b.wrapPresent = func(p *presentFile) PresentStore {
		if p.path != b.presentPath(a) || held.presentFile != nil {
			return p
		}
		held.presentFile = p
		return held
	}
	t.Cleanup(func() { b.wrapPresent = nil })
	f, err := b.form(a)
	if err != nil {
		t.Fatal(err)
	}
	drainThrough(f, func(batch []*formWrite) {
		if slices.ContainsFunc(batch, func(w *formWrite) bool { return w.sealing }) && !b.goingNow(a) {
			t.Error("the move sealed the form before it marked it going: a drop between the two would write a line")
		}
	})
	dropped := make(chan error, 1)
	b.removeStage = func(id, stage string) {
		if id != a || stage != "moving" {
			return
		}
		held.hold.Store(true)
		go func() {
			_, err := b.DropForm(w, a)
			dropped <- err
		}()
		select {
		case <-held.began:
			t.Error("a drop judged after the seal began a present fsync")
			held.gate <- nil
		case err := <-dropped:
			dropped <- err
		case <-time.After(10 * time.Second):
			t.Error("the drop was not answered")
		}
	}
	if err := b.RemoveMoved(c, token, b.StudiersOfEach(c.TrunkIDs())); err != nil {
		t.Fatal(err)
	}
	if err := <-dropped; err != nil {
		t.Errorf("the drop: %v", err)
	}
	if snap, err := b.FormState(w); err != nil || slices.Contains(studiesOf(snap), a) {
		t.Errorf("the studier still declares the moved form (%v)", err)
	}
	for _, path := range []string{held.path, held.logPath()} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the moved form left %s (%v)", filepath.Base(path), err)
		}
	}
}

// The line such a drop skipped is made good once the form is no longer going:
// a move that failed, or was cut, after the seal leaves no studier counted.
func TestADropSkippedUnderAMoveThatDidNotFinishIsReconciled(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopened %v", reopen), func(t *testing.T) {
			dir := t.TempDir()
			b, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { b.Close() })
			a, child, w := movingPair(t, b)
			c, token := exportedForMove(t, b, a)
			told := b.StudiersOfEach(c.TrunkIDs())
			if _, err := b.StudyForm(w, child, nil); err != nil {
				t.Fatal(err)
			}
			release := b.HoldGoing(c.TrunkIDs())
			if err := b.RemoveMoved(c, token, told); !errors.Is(err, ErrStudiersChanged) {
				t.Fatalf("the move: %v, want ErrStudiersChanged from the child", err)
			}
			if f, err := b.form(a); err != nil || !sealedForUnlink(f.Read().Snapshot) {
				t.Fatalf("the failed move did not leave %s sealed (%v)", a, err)
			}
			if _, err := b.DropForm(w, a); err != nil {
				t.Fatal(err)
			}
			if _, held := startOf(b, a, w); !held {
				t.Fatal("the drop wrote its line while the form was going")
			}
			release()
			if reopen {
				b.Close()
				if b, err = NewXwalBackend(dir, 0); err != nil {
					t.Fatal(err)
				}
			}
			b.ReconcileStudyIndex()
			if of := b.StudiersOf(a); len(of) != 0 {
				t.Fatalf("the served form still counts %v", of)
			}
			if _, err := b.DropForm(w, child); err != nil {
				t.Fatal(err)
			}
			if err := b.SettleDroppedStudy(w, child); err != nil {
				t.Fatal(err)
			}
			if err := b.Remove(child, false); err != nil {
				t.Fatal(err)
			}
			b.buryAsHusk(a)
			b.CollectHusks()
			if _, here := b.store.trunks.Kind(a); here {
				t.Fatal("the husk of the form was not collected")
			}
		})
	}
}

// A form dropped with a present line not yet durable: whoever reads the
// sidecar next, a reopened form or a reader of the index, syncs it before it
// shows the line, and syncs nothing once the line has landed.
func TestALineLeftInFlightIsNotShownAfterAReopenBeforeItIsDurable(t *testing.T) {
	for _, later := range []bool{false, true} {
		t.Run(fmt.Sprintf("written while an earlier fsync flew %v", later), func(t *testing.T) {
			b, err := NewXwalBackend(t.TempDir(), 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { b.Close() })
			src := newBoardForm(t, b)
			ws := newWatchers(t, b, 2)
			b.dropForm(src)
			opens := make(chan *heldFsync, 8)
			b.wrapPresent = func(p *presentFile) PresentStore {
				if p.path != b.presentPath(src) {
					return p
				}
				h := &heldFsync{presentFile: p, gate: make(chan error), began: make(chan struct{}, 8)}
				h.hold.Store(true)
				opens <- h
				return h
			}
			t.Cleanup(func() { b.wrapPresent = nil })
			began := func(h *heldFsync, what string) {
				t.Helper()
				select {
				case <-h.began:
				case <-time.After(10 * time.Second):
					t.Fatalf("%s began no fsync", what)
				}
			}
			f, err := b.form(src)
			if err != nil {
				t.Fatal(err)
			}
			closed := <-opens
			answers := make(chan error, 2)
			register := func(w string) {
				go func() { _, err := b.retainStudy(src, w, 1); answers <- err }()
			}
			last := ws[0]
			register(last)
			began(closed, "the register")
			if later {
				last = ws[1]
				register(last)
				for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
					if head, _ := f.HeadPresent(); holds(head, studierKey(last)) {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("the second register was not judged")
					}
				}
				closed.gate <- nil
				if err := <-answers; err != nil {
					t.Fatal(err)
				}
				began(closed, "the second register")
			}
			b.dropForm(src)

			readers := []struct {
				name string
				read func() (bool, error)
			}{
				{"a reader of the index", func() (bool, error) {
					ix, err := b.StudyIndexOf(src)
					_, ok := ix.Studiers[bare(last)]
					return ok, err
				}},
				{"the reopened form", func() (bool, error) {
					f, err := b.form(src)
					if err != nil {
						return false, err
					}
					present, _ := f.Present()
					return holds(present, studierKey(last)), nil
				}},
			}
			for _, r := range readers {
				type answer struct {
					shown bool
					err   error
				}
				got := make(chan answer, 1)
				go func() { shown, err := r.read(); got <- answer{shown, err} }()
				h := <-opens
				select {
				case <-h.began:
				case a := <-got:
					t.Fatalf("%s answered (line shown %v, err %v) before the line was durable", r.name, a.shown, a.err)
				case <-time.After(10 * time.Second):
					t.Fatalf("%s neither answered nor synced", r.name)
				}
				select {
				case <-got:
					t.Fatalf("%s answered while its fsync was in flight", r.name)
				case <-time.After(50 * time.Millisecond):
				}
				h.gate <- nil
				if a := <-got; a.err != nil || !a.shown {
					t.Fatalf("%s: line shown %v, err %v after the fsync", r.name, a.shown, a.err)
				}
				h.hold.Store(false)
			}

			closed.gate <- nil
			if err := <-answers; err != nil {
				t.Fatal(err)
			}
			b.dropForm(src)
			if _, err := b.StudyIndexOf(src); err != nil {
				t.Fatal(err)
			}
			if h := <-opens; h.maxFlying.Load() != 0 {
				t.Fatal("a read of a sidecar with nothing in flight fsynced it")
			}
		})
	}
}

// diskWithoutSync fails its fsync alone, so what it refused can be taken back.
type diskWithoutSync struct{ *presentFile }

func (diskWithoutSync) Sync() func() error { return func() error { return errors.New("EIO") } }

type brokenDisk struct{ *presentFile }

func (brokenDisk) Sync() func() error { return func() error { return errors.New("EIO") } }

func (brokenDisk) Reset(form.Snapshot, uint64) error { return errors.New("EIO") }

// A line lands or is taken back, and either clears the sidecar's unsynced
// mark. When neither worked the mark stays, and it goes with the form.
func TestAnUnsyncedMarkGoesWithItsForm(t *testing.T) {
	for _, how := range []string{"deleted", "moved"} {
		t.Run(how, func(t *testing.T) {
			b := moveBackend(t)
			marks := func() int { return len(b.store.unsyncedPresent.all()) }
			a, _, w := movingPair(t, b)
			c, token := exportedForMove(t, b, a)
			if n := marks(); n != 0 {
				t.Fatalf("%d marks left by a study that landed", n)
			}
			b.dropForm(a)
			b.wrapPresent = func(p *presentFile) PresentStore {
				if p.path == b.presentPath(a) {
					return brokenDisk{p}
				}
				return p
			}
			if err := b.releaseStudy(a, w); !errors.Is(err, ErrFormUnavailable) {
				t.Fatalf("a release on a broken disk: %v", err)
			}
			b.wrapPresent = nil
			b.dropForm(a)
			if n := marks(); n != 1 {
				t.Fatalf("%d marks after a line that neither landed nor was taken back, want 1", n)
			}
			var err error
			if how == "deleted" {
				err = b.Remove(a, true)
			} else {
				err = b.RemoveMoved(c, token, b.StudiersOfEach(c.TrunkIDs()))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, here := b.store.trunks.Kind(a); here {
				t.Fatal("the form is still here")
			}
			if n := marks(); n != 0 {
				t.Fatalf("%d marks left after the form was %s", n, how)
			}
		})
	}
}

// Another writer folds the log between a reader's two reads of the sidecar:
// the reader still sees every studier.
func TestALoadThatAFoldRunsAcrossMissesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_studiers", "abc.json")
	writer := &presentFile{path: path}
	snap := form.Snapshot{}
	commit := func(i int) {
		t.Helper()
		delta := form.Build(snap, rawValues(map[string]string{studierKey(fmt.Sprintf("%032x", i)): `{"from":1}`}), nil)
		snap = snap.Apply(delta)
		if _, err := writer.Stage(PresentChange{Snapshot: snap, Version: uint64(i), Delta: delta}); err != nil {
			t.Fatal(err)
		}
		if err := writer.Commit(uint64(i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < presentCompactEvery; i++ {
		commit(i)
	}
	folded := false
	reader := &presentFile{path: path, testLoad: func(string) {
		if !folded {
			folded = true
			commit(presentCompactEvery)
		}
	}}
	present, _, err := loadPresent(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !folded || writer.lines != 0 {
		t.Fatal("the log was not folded inside the load")
	}
	if ix, _ := studierEntries(present); len(ix.Studiers) != presentCompactEvery {
		t.Fatalf("the load holds %d studiers, want %d", len(ix.Studiers), presentCompactEvery)
	}
}

// lateReset takes the writer's line back while the reader fsyncs it.
type lateReset struct {
	*presentFile
	during func()
}

func (l *lateReset) Sync() func() error {
	sync := l.presentFile.Sync()
	return func() error {
		err := sync()
		l.during()
		return err
	}
}

// A reader that finds a line in flight fsyncs it before it shows it. The
// writer's own fsync may fail meanwhile and the line be taken back: then it is
// not shown.
func TestALineTakenBackWhileAReaderSyncsItIsNotShown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_studiers", "abc.json")
	var marks unsyncedMarks
	writer := &presentFile{path: path, unsynced: &marks}
	kept := form.Snapshot{}.Apply(presentPatch(map[string]string{"studier.a": `{"from":1}`}))
	if err := writer.Reset(kept, 1); err != nil {
		t.Fatal(err)
	}
	delta := form.Build(kept, rawValues(map[string]string{"studier.b": `{"from":1}`}), nil)
	if _, err := writer.Stage(PresentChange{Snapshot: kept.Apply(delta), Version: 2, Delta: delta}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Write(2); err != nil {
		t.Fatal(err)
	}
	resets := 0
	reader := &lateReset{presentFile: &presentFile{path: path, unsynced: &marks}, during: func() {
		if resets++; resets == 1 {
			writer.Synced(errors.New("EIO"))
			if err := writer.Reset(kept, 1); err != nil {
				t.Error(err)
			}
		}
	}}
	present, version, err := loadPresent(reader)
	if err != nil {
		t.Fatal(err)
	}
	if resets != 1 {
		t.Fatalf("the line was taken back %d times inside the reader's fsync, want once", resets)
	}
	if holds(present, "studier.b") || !holds(present, "studier.a") || version != 1 {
		t.Fatalf("the reader shows a line that was taken back (b %v, a %v, version %d)", holds(present, "studier.b"), holds(present, "studier.a"), version)
	}
}

// The mark is one writer's: a writer that lands late does not clear the mark
// the next writer of the same sidecar has set.
func TestAMarkIsClearedOnlyByTheWriterThatSetIt(t *testing.T) {
	var marks unsyncedMarks
	old, next := &presentFile{}, &presentFile{}
	for i, step := range []struct {
		do   func()
		want bool
	}{
		{func() { marks.set("s", old) }, true},
		{func() { marks.set("s", next) }, true},
		{func() { marks.clear("s", old) }, true},
		{func() { marks.clear("s", next) }, false},
	} {
		if step.do(); marks.on("s") != step.want {
			t.Fatalf("after step %d the mark is on %v, want %v", i, marks.on("s"), step.want)
		}
	}
}

// Many forms mark and clear at once, with no lock: no mark is lost and none is
// left, and a writer clears only its own.
func TestUnsyncedMarksOfManyWritersAtOnce(t *testing.T) {
	var marks unsyncedMarks
	first, second := &presentFile{}, &presentFile{}
	marks.change(func(map[string]*presentFile) bool { return true }, func(next map[string]*presentFile) {
		marks.set("second", second)
		next["first"] = first
	})
	if !marks.on("first") || !marks.on("second") {
		t.Fatalf("a mark set in the middle of another's swap: first %v, second %v, want both", marks.on("first"), marks.on("second"))
	}
	marks.clear("first", first)
	marks.clear("second", second)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			path, mine, other := fmt.Sprint(i), &presentFile{}, &presentFile{}
			for range 500 {
				marks.set(path, mine)
				marks.clear(path, other)
				if !marks.on(path) {
					t.Errorf("the mark of %s is gone while its writer still needs it", path)
					return
				}
				marks.clear(path, mine)
				if marks.on(path) {
					t.Errorf("the mark of %s stayed after its writer cleared it", path)
					return
				}
			}
		})
	}
	wg.Wait()
	if left := marks.all(); len(left) != 0 {
		t.Fatalf("%d marks left", len(left))
	}
}

// drainThrough shows each batch to see before the form's one drainer runs it.
func drainThrough(f *Form, see func([]*formWrite)) {
	f.q = actor.NewLazy(formBatch, time.Duration(formLinger.Load()), func(batch []*formWrite) {
		see(batch)
		f.runBatch(batch)
	})
}

func movingPair(t *testing.T, b *XwalBackend) (a, child, studier string) {
	t.Helper()
	outfit, err := b.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{"credo": json.RawMessage(`"figaro"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if a, err = b.CreateConversation(outfit); err != nil {
		t.Fatal(err)
	}
	if studier, err = b.CreateConversation(outfit); err != nil {
		t.Fatal(err)
	}
	at := talk(t, b, a, 1, "alpha")
	if child, _, err = b.ForkWith(a, at, birth("child")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.StudyForm(studier, a, nil); err != nil {
		t.Fatal(err)
	}
	return a, child, studier
}

func exportedForMove(t *testing.T, b *XwalBackend, id string) (xwal.Component, string) {
	t.Helper()
	const token = "feedf00d"
	out, err := b.ExportComponent(id, token)
	if err != nil {
		t.Fatal(err)
	}
	out.Close()
	return out.Component, token
}
