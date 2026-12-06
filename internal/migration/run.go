package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/jack-work/figaro/internal/store"
)

const (
	reserveSlack = 512 * mib
	shutBound    = 5 * time.Second
)

type Options struct {
	// State is boot.StateDir(): the parent of arias, and the home of the
	// intent and refusal records.
	State       string
	Revision    string
	Release     string
	SegmentSize int
	// Progress is told the stage and is bumped as work lands; a start whose
	// counter stops is a stall.
	Progress func(stage string, n int64)
	// Method and Swap force a copy method or swap primitive; empty probes.
	Method string
	Swap   string
	Free   func(dir string) (int64, error)
	Now    func() time.Time
	Hooks  Hooks
}

// Hooks are the failpoints the crash tests stop the process at.
type Hooks struct {
	At         func(point string)
	AfterSteps func(*store.XwalBackend) error
}

type Result struct {
	Plan    store.Plan
	Repairs []store.RepairReport
	Record  *Record
	Unclean bool
	Bytes   int64
	Files   int64
	Copy    time.Duration
	Steps   time.Duration
}

func (o *Options) fill() {
	if o.Progress == nil {
		o.Progress = func(string, int64) {}
	}
	if o.Free == nil {
		o.Free = freeBytes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Hooks.At == nil {
		o.Hooks.At = func(string) {}
	}
}

func (o *Options) bump(stage string) func(int64) {
	return func(n int64) { o.Progress(stage, n) }
}

// Prepare runs under .daemon.lock, before anything opens the store: recover
// an earlier attempt, repair in place, and run any pending one-way step on a
// copy that is swapped in and committed. On return without error arias is a
// store this build opens as it is.
func Prepare(ctx context.Context, opt Options) (Result, error) {
	opt.fill()
	d := dirs{state: opt.State}
	var res Result
	if err := os.MkdirAll(d.state, 0o700); err != nil {
		return res, err
	}
	opt.Progress("recovering", 1)
	if err := recoverAttempt(d, opt.Now, opt.Hooks.At, opt.bump("recovering")); err != nil {
		if errors.Is(err, ErrFutureRecord) {
			return res, &Refusal{Kind: KindStep, Reason: err.Error(), Err: err, future: true}
		}
		return res, err
	}
	plan, err := store.PlanSteps(d.live())
	res.Plan = plan
	if errors.Is(err, store.ErrFutureStore) {
		return res, &Refusal{Kind: KindStep, Reason: err.Error() + "; upgrade figaro", Err: err, future: true}
	}
	if err != nil {
		return res, err
	}
	reps, err := store.RunRepairs(d.live(), opt.bump("repairing"))
	res.Repairs = reps
	if err != nil {
		return res, err
	}
	if !plan.Pending() {
		return res, removeDurable(d.refused())
	}
	if err := shortCircuit(d, opt); err != nil {
		return res, err
	}
	return migrate(ctx, d, opt, res)
}

func shortCircuit(d dirs, opt Options) error {
	r, err := readRefused(d.refused())
	if err != nil || r == nil {
		return err
	}
	switch r.Kind {
	case KindStep:
		fp, err := fingerprint(d.live())
		if err != nil {
			return err
		}
		if r.Revision == opt.Revision && r.Fingerprint == fp {
			return &Refusal{Kind: KindStep, Reason: r.Reason, Clear: clearText(d.refused())}
		}
	case KindSpace:
		free, err := opt.Free(d.state)
		if err != nil {
			return err
		}
		if free < r.Need {
			prev, _ := exists(d.prev())
			return &Refusal{Kind: KindSpace, Reason: spaceReason(d.state, r.Need, free, prev)}
		}
	}
	return removeDurable(d.refused())
}

type plannedCopy struct {
	method string
	swap   string
	need   int64
	size   tally
}

func preflight(ctx context.Context, d dirs, opt Options, plan store.Plan) (plannedCopy, error) {
	var pc plannedCopy
	mounted, err := mountRoot(d.live())
	if err != nil {
		return pc, err
	}
	if mounted {
		return pc, &stepError{step: "preflight", err: fmt.Errorf("%s is a mount point of its own: a copy beside it cannot be swapped in (EXDEV)", d.live())}
	}
	if pc.size, err = measure(ctx, d.live(), opt.bump("measuring")); err != nil {
		return pc, err
	}
	pc.method = opt.Method
	if pc.method == "" {
		pc.method = probeMethod(d)
	}
	if pc.swap = opt.Swap; pc.swap == "" {
		if pc.swap, err = probeSwap(d.state); err != nil {
			return pc, err
		}
	}
	if pc.method == methodCopy {
		pc.need = pc.size.bytes + pc.size.bytes/10 + reserveSlack
	} else {
		pc.need = reserveSlack
		for _, top := range plan.Rewrites {
			pc.need += pc.size.top[top]
		}
	}
	return pc, nil
}

func probeMethod(d dirs) string {
	if isSubvolume(d.live()) {
		return methodSnapshot
	}
	if nativeSwap == swapSwap {
		return methodClone
	}
	if reflinks(d) {
		return methodReflink
	}
	return methodCopy
}

func reflinks(d dirs) bool {
	in, err := os.Open(filepath.Join(d.live(), "xwal.json"))
	if err != nil {
		return false
	}
	defer in.Close()
	out, err := os.CreateTemp(d.state, ".reflink-probe-")
	if err != nil {
		return false
	}
	defer os.Remove(out.Name())
	defer out.Close()
	return cloneFile(out, in) == nil
}

type stepError struct {
	step string
	err  error
}

func (e *stepError) Error() string { return e.step + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

func migrate(ctx context.Context, d dirs, opt Options, res Result) (Result, error) {
	plan := res.Plan
	pc, err := preflight(ctx, d, opt, plan)
	if err != nil {
		return res, refuse(d, opt, nil, err, reserveSlack)
	}
	free, err := opt.Free(d.state)
	if err != nil {
		return res, err
	}
	need := max(pc.need, free+reserveSlack)
	if free < pc.need {
		prev, _ := exists(d.prev())
		reason := spaceReason(d.state, pc.need, free, prev)
		return res, writeRefusal(d, opt, Refused{Kind: KindSpace, Reason: reason, Need: pc.need}, nil)
	}
	id, err := newID()
	if err != nil {
		return res, err
	}
	rec := Record{
		V: recordVersion, ID: id, Revision: opt.Revision, Release: opt.Release,
		Started: opt.Now().UnixMilli(), Method: pc.method, Swap: pc.swap,
		From: plan.From, To: plan.To, Steps: plan.Steps,
	}
	res.Record = &rec
	if err := writeRecord(d.record(), rec); err != nil {
		return res, err
	}
	opt.Hooks.At("intent")
	slog.Info("store migration: copying", "id", id, "method", pc.method, "swap", pc.swap,
		"bytes", pc.size.bytes, "files", pc.size.files, "steps", plan.Steps)

	start := time.Now()
	n, err := makeCopy(ctx, d, opt, pc, id)
	res.Bytes, res.Files, res.Copy = n.bytes, n.files, time.Since(start)
	if err != nil {
		return res, refuse(d, opt, &rec, err, need)
	}
	opt.Hooks.At("copied")

	start = time.Now()
	stepsFrom := start.Add(-time.Second)
	rep, err := runSteps(ctx, d, opt)
	res.Steps = time.Since(start)
	res.Unclean = rep.Unclean
	if err != nil {
		return res, refuse(d, opt, &rec, err, need)
	}
	opt.Progress("syncing", 1)
	if err := syncWritten(d.next(), stepsFrom, opt.bump("syncing")); err != nil {
		return res, refuse(d, opt, &rec, err, need)
	}
	opt.Hooks.At("synced")
	if err := ctx.Err(); err != nil {
		return res, refuse(d, opt, &rec, err, need)
	}

	opt.Progress("swapping", 1)
	if err := swapIn(d, pc.swap, opt.Hooks.At); err != nil {
		return res, refuse(d, opt, &rec, err, need)
	}
	opt.Hooks.At("swapped")
	rec.Committed = opt.Now().UnixMilli()
	if err := writeRecord(d.record(), rec); err != nil {
		return res, refuse(d, opt, &rec, err, need)
	}
	opt.Hooks.At("committed")
	slog.Info("store migration: committed", "id", id, "copy_ms", res.Copy.Milliseconds(),
		"steps_ms", res.Steps.Milliseconds(), "unclean", res.Unclean)
	if err := removeDurable(d.refused()); err != nil {
		return res, err
	}
	opt.Progress("cleaning", 1)
	return res, finish(d, &rec, opt.Now, opt.Hooks.At)
}

type copied struct{ bytes, files int64 }

func makeCopy(ctx context.Context, d dirs, opt Options, pc plannedCopy, id string) (copied, error) {
	bump := opt.bump("copying")
	whole := func(clone func(string, string) error) (bool, error) {
		err := clone(d.live(), d.next())
		if errors.Is(err, errNoClone) || errors.Is(err, os.ErrPermission) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		bump(1)
		return true, nil
	}
	var done bool
	var err error
	switch pc.method {
	case methodSnapshot:
		done, err = whole(snapshot)
	case methodClone:
		done, err = whole(cloneTree)
	}
	if err != nil {
		return copied{}, err
	}
	if done {
		if err := writeID(d, id); err != nil {
			return copied{}, err
		}
		return copied{bytes: pc.size.bytes, files: pc.size.files}, nil
	}
	info, err := os.Stat(d.live())
	if err != nil {
		return copied{}, err
	}
	if err := os.Mkdir(d.next(), info.Mode().Perm()); err != nil {
		return copied{}, err
	}
	if err := writeID(d, id); err != nil {
		return copied{}, err
	}
	c := &copier{ctx: ctx, reflink: pc.method != methodCopy, progress: bump,
		onFile: func() { opt.Hooks.At("copy-file") }}
	n := func() copied { return copied{c.bytes.Load(), c.files.Load()} }
	if err := c.tree(d.live(), d.next()); err != nil {
		return n(), err
	}
	if err := syncDir(d.next()); err != nil {
		return n(), err
	}
	return n(), syncDir(d.state)
}

func writeID(d dirs, id string) error {
	if err := writeDurable(filepath.Join(d.next(), idName), []byte(id+"\n")); err != nil {
		return err
	}
	return syncDir(d.state)
}

// runSteps opens the copy in a goroutine so a SIGTERM is answered within
// shutBound; the copy is discarded either way.
func runSteps(ctx context.Context, d dirs, opt Options) (store.CopyReport, error) {
	opt.Progress("migrating", 1)
	type out struct {
		rep store.CopyReport
		err error
	}
	ch := make(chan out, 1)
	go func() {
		rep, err := store.MigrateCopy(d.next(), d.live(), store.CopyOptions{
			SegmentSize: opt.SegmentSize, AfterSteps: opt.Hooks.AfterSteps,
		})
		ch <- out{rep, err}
	}()
	select {
	case o := <-ch:
		if o.err != nil {
			return o.rep, &stepError{step: "migrating the copy", err: o.err}
		}
		return o.rep, nil
	case <-ctx.Done():
	}
	select {
	case o := <-ch:
		if o.err != nil {
			return o.rep, errors.Join(ctx.Err(), o.err)
		}
		return o.rep, ctx.Err()
	case <-time.After(shutBound):
		return store.CopyReport{}, fmt.Errorf("%w: the copy's open did not return within %s", ctx.Err(), shutBound)
	}
}

// refuse undoes an uncommitted attempt and records the failure if it will
// recur.
func refuse(d dirs, opt Options, rec *Record, cause error, need int64) error {
	if rec != nil && !errors.Is(cause, context.Canceled) {
		if err := undo(d, rec, opt.bump("discarding")); err != nil {
			slog.Error("store migration: the copy was not discarded; the next start does it", "err", err)
		}
	}
	var se *stepError
	inSteps := errors.As(cause, &se)
	switch classify(cause, inSteps) {
	case KindStep:
		step := "migration"
		if se != nil {
			step = se.step
		}
		return writeRefusal(d, opt, Refused{Kind: KindStep, Step: step, Reason: cause.Error()}, cause)
	case KindSpace:
		free, _ := opt.Free(d.state)
		prev, _ := exists(d.prev())
		return writeRefusal(d, opt, Refused{Kind: KindSpace, Reason: spaceReason(d.state, need, free, prev) + ": " + cause.Error(), Need: need}, cause)
	}
	return cause
}

func writeRefusal(d dirs, opt Options, r Refused, cause error) error {
	fp, err := fingerprint(d.live())
	if err != nil {
		return errors.Join(cause, err)
	}
	r.V, r.Revision, r.Fingerprint, r.At = 1, opt.Revision, fp, opt.Now().UnixMilli()
	raw, err := jsonIndent(r)
	if err != nil {
		return errors.Join(cause, err)
	}
	if err := writeDurable(d.refused(), raw); err != nil {
		return errors.Join(cause, err)
	}
	ref := &Refusal{Kind: r.Kind, Reason: r.Reason, Err: cause}
	if r.Kind == KindStep {
		ref.Clear = clearText(d.refused())
	}
	return ref
}
