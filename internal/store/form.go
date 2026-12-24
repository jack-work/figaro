package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/figwal/disk"
	"github.com/jack-work/figaro/internal/actor"
	"github.com/jack-work/figaro/internal/formguard"
	figOtel "github.com/jack-work/figaro/internal/otel"
)

type Form struct {
	log   FormLog
	q     *actor.Lazy[*formWrite]
	state atomic.Pointer[formState]

	tick atomic.Pointer[chan struct{}]

	sinks  atomic.Pointer[[]func(Commit)]
	sealed atomic.Bool
	subs   atomic.Pointer[[]*Subscription]
	closed atomic.Bool
	failed atomic.Pointer[formFailure]

	ckpt       sync.WaitGroup
	ckptGate   sync.Mutex
	ckptMu     sync.Mutex
	ckptBusy   atomic.Bool
	ckptLast   atomic.Uint64
	ckptLastAt atomic.Int64
	touched    sync.Map

	// cold holds the last range read below the resident window. History below
	// the window never changes, so a read inside the range is served from
	// memory, and a read that starts inside it and ends past it decodes only
	// the part past it: each turn's opening and its seal re-read the turn's
	// window from the same start with a later end.
	cold atomic.Pointer[coldRange]

	presentOnly bool
}

// coldRange is immutable once published: an extension builds a new one.
type coldRange struct {
	after, upTo uint64
	ps          []VersionedPatch
	bytes       int64
}

// A form keeps at most this much of its last cold read, by count and by
// bytes, like the resident window it sits under.
const (
	coldMemoMax   = 4096
	coldMemoBytes = 512 << 10
)

type formFailure struct{ err error }

type formState struct {
	snap        form.Snapshot
	version     uint64
	patches     []VersionedPatch
	windowBytes int64
	trimmed     uint64
	seqs        map[string]uint64

	present        form.Snapshot
	presentVersion uint64
}

type Origin struct {
	Principal string   `json:"principal,omitempty"`
	Client    string   `json:"client,omitempty"`
	Seq       uint64   `json:"seq,omitempty"`
	Aria      string   `json:"aria,omitempty"`
	Roles     []string `json:"roles,omitempty"`
}

func (o Origin) key() string {
	return strconv.Itoa(len(o.Principal)) + ":" + o.Principal + o.Client
}

func (o Origin) Tag() string {
	if o.Client == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(o.key()))
	return hex.EncodeToString(sum[:8])
}

type Commit struct {
	Version uint64
	Patch   message.Patch
	Origin  Origin
}

type formRecord struct {
	message.Patch
	Principal string   `json:"principal,omitempty"`
	Client    string   `json:"client,omitempty"`
	Seq       uint64   `json:"seq,omitempty"`
	Aria      string   `json:"aria,omitempty"`
	Roles     []string `json:"roles,omitempty"`
}

func (r formRecord) origin() Origin {
	return Origin{Principal: r.Principal, Client: r.Client, Seq: r.Seq, Aria: r.Aria, Roles: r.Roles}
}

func recordOf(patch message.Patch, o Origin) formRecord {
	return formRecord{Patch: patch, Principal: o.Principal, Client: o.Client, Seq: o.Seq, Aria: o.Aria, Roles: o.Roles}
}

type formWrite struct {
	patch     message.Patch
	ifVersion uint64
	intent    Intent
	priv      bool
	rename    bool
	unsynced  bool
	origin    Origin
	present   message.Patch
	guards    []formguard.Guard
	result    formResult
	done      atomic.Bool
}

type FormWrite struct {
	Patch     message.Patch
	IfVersion uint64
	Intent    Intent
	Origin    Origin
	Present   message.Patch
	Guards    []formguard.Guard
}

type FormVerdict struct {
	Version        uint64
	Applied        message.Patch
	Duplicate      bool
	PresentVersion uint64
}

type Intent uint8

const (
	Ensure Intent = iota
	Assert
)

type formResult struct {
	version        uint64
	presentVersion uint64
	present        bool
	nextPresent    form.Snapshot
	applied        message.Patch
	next           form.Snapshot
	err            error
	duplicate      bool
}

type FormLog interface {
	AppendPatch(payload []byte) (uint64, error)
	SyncThrough(index uint64) error
	RangePatches(from, upTo uint64, fn func(index uint64, payload []byte) error) error
	DiscardFrom(index uint64) error
}

type FormBaseLog interface {
	FormLog
	Base() FormBase
	Floor() uint64
}

type FormBase struct {
	Snapshot form.Snapshot
	Version  uint64
	Seqs     map[string]uint64
}

func OpenForm(log FormLog) (*Form, error) {
	st := &formState{}
	if bl, ok := log.(FormBaseLog); ok {
		b := bl.Base()
		st.snap, st.version, st.seqs = b.Snapshot, b.Version, b.Seqs
		st.trimmed = st.version
	}
	return openFormFrom(log, st, 0)
}

func openFormFrom(log FormLog, st *formState, from uint64) (*Form, error) {
	f := &Form{log: log}
	if err := log.RangePatches(from, 0, func(index uint64, payload []byte) error {
		var rec formRecord
		if err := json.Unmarshal(payload, &rec); err != nil {
			return err
		}
		p := rec.Patch
		if k := rec.origin().key(); rec.Seq > 0 && rec.Seq > st.seqs[k] {
			if st.seqs == nil {
				st.seqs = map[string]uint64{}
			}
			st.seqs[k] = rec.Seq
		}
		st.snap = st.snap.Apply(p)
		st.version = index
		if !p.IsIdentity() {
			st.windowBytes += int64(p.ApproxBytes())
			st.patches, st.trimmed, st.windowBytes = trimPatches(
				append(st.patches, VersionedPatch{Version: index, Patch: p}), st.trimmed, st.windowBytes)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	f.state.Store(st)
	if form.RuntimeHas(st.snap, TombstoneKey) {
		f.sealed.Store(true)
	}
	tick := make(chan struct{})
	f.tick.Store(&tick)
	empty := []func(Commit){}
	f.sinks.Store(&empty)
	subsInit(&f.subs)
	f.q = actor.NewLazy(formBatch, time.Duration(formLinger.Load()), f.runBatch)
	if marks := MarksOf(st.snap); len(marks) > 0 {
		f.ckptLast.Store(slices.Max(slices.Collect(maps.Keys(marks))))
	}
	f.ckptLastAt.Store(time.Now().UnixMilli())
	return f, nil
}

func (f *Form) inheritedAt() (*formState, bool) {
	st := f.state.Load()
	if st == nil || f.sealed.Load() {
		return nil, false
	}
	cp := &formState{
		snap:        st.snap,
		version:     st.version,
		windowBytes: st.windowBytes,
		trimmed:     st.trimmed,
		patches:     append([]VersionedPatch(nil), st.patches...),
	}
	if st.seqs != nil {
		cp.seqs = make(map[string]uint64, len(st.seqs))
		for k, v := range st.seqs {
			cp.seqs[k] = v
		}
	}
	return cp, true
}

const formBatch = 64

var (
	patchWindow      atomic.Int64
	patchWindowBytes atomic.Int64
	patchSlack       = 256
)

func init() {
	patchWindow.Store(2048)
	patchWindowBytes.Store(256 << 10)
}

func SetPatchWindow(n int) { patchWindow.Store(int64(n)) }

func SetPatchWindowBytes(n int64) { patchWindowBytes.Store(n) }

var formLinger atomic.Int64

func init() { formLinger.Store(int64(2 * time.Second)) }

func SetFormLinger(d time.Duration) {
	if d < 0 {
		d = 0
	}
	formLinger.Store(int64(d))
}

func (f *Form) Snapshot() (form.Snapshot, uint64) {
	st := f.state.Load()
	return st.snap, st.version
}

func (f *Form) Read() FormAt {
	st := f.state.Load()
	return FormAt{Snapshot: st.snap, Version: st.version}
}

type FormAt struct {
	Snapshot form.Snapshot
	Version  uint64
}

func (f *Form) PatchesBetween(after, upTo uint64) ([]VersionedPatch, error) {
	st := f.state.Load()
	ps := st.patches
	if upTo <= after {
		figOtel.RecordFormPatchRead(context.Background(), 0, len(ps))
		return nil, nil
	}
	if st.trimmed > 0 && after < st.trimmed {
		coldEnd := upTo
		if st.trimmed < coldEnd {
			coldEnd = st.trimmed
		}
		fromLog, err := f.coldPatches(after, coldEnd)
		if err != nil {
			return nil, err
		}
		if upTo > st.trimmed {
			tail := patchRange(ps, st.trimmed, upTo)
			if len(tail) > 0 {
				fromLog = append(fromLog, tail...)
			}
		}
		figOtel.RecordFormPatchRead(context.Background(), len(fromLog), len(ps))
		return fromLog[:len(fromLog):len(fromLog)], nil
	}
	out := patchRange(ps, after, upTo)
	figOtel.RecordFormPatchRead(context.Background(), len(out), len(ps))
	return out, nil
}

func SlicePatches(ps []VersionedPatch, after, upTo uint64) []VersionedPatch {
	return patchRange(ps, after, upTo)
}

type FormSince struct {
	Snapshot form.Snapshot
	Version  uint64
	Delta    bool
	Patches  []VersionedPatch
}

func (f *Form) Since(since uint64) FormSince {
	st := f.state.Load()
	full := FormSince{Snapshot: st.snap, Version: st.version}
	switch {
	case since == 0 || since > st.version:
		return full
	case since == st.version:
		return FormSince{Version: st.version, Delta: true}
	}
	if st.trimmed > 0 && since < st.trimmed {
		coldEnd := st.version
		if st.trimmed < coldEnd {
			coldEnd = st.trimmed
		}
		fromLog, err := f.patchesFromLog(since, coldEnd)
		if err != nil {
			return full
		}
		if st.version > st.trimmed {
			tail := patchRange(st.patches, st.trimmed, st.version)
			if len(tail) > 0 {
				fromLog = append(fromLog, tail...)
			}
		}
		return FormSince{Version: st.version, Delta: true, Patches: fromLog}
	}
	return FormSince{Version: st.version, Delta: true, Patches: patchRange(st.patches, since, st.version)}
}

func (f *Form) PatchFloor() uint64 {
	if bl, ok := f.log.(FormBaseLog); ok {
		return bl.Floor()
	}
	return 0
}

func (f *Form) Base() FormBase {
	if bl, ok := f.log.(FormBaseLog); ok {
		return bl.Base()
	}
	return FormBase{}
}

type formStateLog interface {
	StateAt(version uint64) (form.Snapshot, error)
}

func (f *Form) StateAt(version uint64) (form.Snapshot, error) {
	st := f.state.Load()
	if version == st.version {
		return st.snap, nil
	}
	if version > st.version {
		return form.Snapshot{}, fmt.Errorf("form: version %d is past the head %d", version, st.version)
	}
	if cl, ok := f.log.(checkpointLog); ok {
		if snap, ok := f.stateFromMark(cl, version); ok {
			return snap, nil
		}
	}
	if sl, ok := f.log.(formStateLog); ok {
		return sl.StateAt(version)
	}
	ps, err := f.PatchesBetween(0, version)
	if err != nil {
		return form.Snapshot{}, err
	}
	snap := form.Snapshot{}
	for _, vp := range ps {
		snap = snap.Apply(vp.Patch)
	}
	return snap, nil
}

// coldPatches returns (after, upTo], which lies below the resident window.
// It reuses the last cold read: a read inside it is served from memory, and a
// read from inside it to past its end decodes only (memo end, upTo]. The
// result is always a fresh slice, since callers append to it.
func (f *Form) coldPatches(after, upTo uint64) ([]VersionedPatch, error) {
	c := f.cold.Load()
	if c == nil || after < c.after || after > c.upTo {
		ps, err := f.patchesFromLog(after, upTo)
		if err != nil {
			return nil, err
		}
		f.keepCold(newColdRange(after, upTo, ps))
		return append([]VersionedPatch(nil), ps...), nil
	}
	if upTo <= c.upTo {
		return append([]VersionedPatch(nil), patchRange(c.ps, after, upTo)...), nil
	}
	more, err := f.patchesFromLog(c.upTo, upTo)
	if err != nil {
		return nil, err
	}
	out := append(append([]VersionedPatch(nil), patchRange(c.ps, after, c.upTo)...), more...)
	f.keepCold(c.extend(upTo, more))
	return out, nil
}

func newColdRange(after, upTo uint64, ps []VersionedPatch) *coldRange {
	c := &coldRange{after: after, upTo: upTo, ps: ps[:len(ps):len(ps)]}
	for _, vp := range ps {
		c.bytes += int64(vp.Patch.ApproxBytes())
	}
	return c
}

func (c *coldRange) extend(upTo uint64, more []VersionedPatch) *coldRange {
	ps := make([]VersionedPatch, 0, len(c.ps)+len(more))
	ps = append(append(ps, c.ps...), more...)
	next := &coldRange{after: c.after, upTo: upTo, ps: ps, bytes: c.bytes}
	for _, vp := range more {
		next.bytes += int64(vp.Patch.ApproxBytes())
	}
	return next
}

// keepCold publishes c when it fits the memo's bounds and otherwise drops the
// memo, so a form never holds more than coldMemoMax patches or coldMemoBytes.
func (f *Form) keepCold(c *coldRange) {
	if len(c.ps) <= coldMemoMax && c.bytes <= coldMemoBytes {
		f.cold.Store(c)
		return
	}
	f.cold.Store(nil)
}

func (f *Form) patchesFromLog(after, upTo uint64) ([]VersionedPatch, error) {
	var out []VersionedPatch
	err := f.log.RangePatches(after+1, upTo, func(index uint64, payload []byte) error {
		var p message.Patch
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		if !p.IsIdentity() {
			out = append(out, VersionedPatch{Version: index, Patch: p})
		}
		return nil
	})
	if err != nil {
		slog.Warn("form patches from log", "after", after, "upTo", upTo, "err", err)
		if errors.Is(err, ErrBelowFloor) {
			return nil, err
		}
		if errors.Is(err, disk.ErrCompacted) {
			return nil, fmt.Errorf("%w: %w", ErrBelowFloor, err)
		}
		return nil, err
	}
	return out, nil
}

func trimPatches(ps []VersionedPatch, trimmed uint64, bytes int64) ([]VersionedPatch, uint64, int64) {
	w := int(patchWindow.Load())
	b := patchWindowBytes.Load()
	overCount := w > 0 && len(ps) > w+patchSlack
	overBytes := b > 0 && bytes > b+b/4 && len(ps) > 1
	if !overCount && !overBytes {
		return ps, trimmed, bytes
	}
	cut := 0
	for cut < len(ps)-1 && ((w > 0 && len(ps)-cut > w) || (b > 0 && bytes > b)) {
		bytes -= int64(ps[cut].Patch.ApproxBytes())
		cut++
	}
	if cut == 0 {
		return ps, trimmed, bytes
	}
	kept := make([]VersionedPatch, len(ps)-cut)
	copy(kept, ps[cut:])
	return kept, ps[cut-1].Version, bytes
}

func patchRange(ps []VersionedPatch, after, upTo uint64) []VersionedPatch {
	if upTo <= after || len(ps) == 0 {
		return nil
	}
	lo := sort.Search(len(ps), func(i int) bool { return ps[i].Version > after })
	hi := sort.Search(len(ps), func(i int) bool { return ps[i].Version > upTo })
	if lo >= hi {
		return nil
	}
	return ps[lo:hi:hi]
}

func (f *Form) Apply(patch message.Patch, ifVersion uint64) (uint64, error) {
	version, _, err := f.ApplyEffect(patch, ifVersion)
	return version, err
}

func (f *Form) ApplyEffect(patch message.Patch, ifVersion uint64) (uint64, message.Patch, error) {
	return f.ApplyEffectIntent(patch, ifVersion, Ensure)
}

func (f *Form) ApplyEffectIntent(patch message.Patch, ifVersion uint64, intent Intent) (uint64, message.Patch, error) {
	return f.applyEffect(patch, ifVersion, intent, false)
}

func (f *Form) ApplyEffectPrivileged(patch message.Patch, ifVersion uint64) (uint64, message.Patch, error) {
	return f.applyEffect(patch, ifVersion, Ensure, true)
}

func SystemPrincipal(cause string) Origin { return Origin{Principal: "system:" + cause} }

func (f *Form) applyPrivilegedBy(patch message.Patch, cause string) (uint64, message.Patch, error) {
	t, err := f.submit(&formWrite{patch: patch, intent: Ensure, priv: true, origin: SystemPrincipal(cause)})
	if err != nil {
		return 0, message.Patch{}, err
	}
	return f.Await(context.Background(), t)
}

func (f *Form) applyDerivedPrivileged(patch message.Patch, ifVersion uint64) (uint64, message.Patch, error) {
	t, err := f.submit(&formWrite{patch: patch, ifVersion: ifVersion, intent: Ensure, priv: true, unsynced: true})
	if err != nil {
		return 0, message.Patch{}, err
	}
	return f.Await(context.Background(), t)
}

func (f *Form) applyRename(patch message.Patch) (uint64, message.Patch, error) {
	t, err := f.submit(&formWrite{patch: patch, intent: Ensure, priv: true, rename: true})
	if err != nil {
		return 0, message.Patch{}, err
	}
	return f.Await(context.Background(), t)
}

func (f *Form) ApplyWrite(in FormWrite) (FormVerdict, error) {
	if in.Origin.Seq > 0 && (in.Intent == Assert || in.IfVersion != 0 || len(in.Guards) > 0) {
		return FormVerdict{}, ErrSeqConditional
	}
	t, err := f.submit(&formWrite{patch: in.Patch, ifVersion: in.IfVersion, intent: in.Intent, origin: in.Origin, present: in.Present, guards: in.Guards})
	if err != nil {
		return FormVerdict{}, err
	}
	version, applied, err := f.Await(context.Background(), t)
	return FormVerdict{Version: version, Applied: applied, Duplicate: t.w.result.duplicate, PresentVersion: t.w.result.presentVersion}, err
}

func (f *Form) LastSeq(principal, client string) uint64 {
	if client == "" {
		return 0
	}
	return f.state.Load().seqs[Origin{Principal: principal, Client: client}.key()]
}

func (f *Form) applyEffect(patch message.Patch, ifVersion uint64, intent Intent, priv bool) (uint64, message.Patch, error) {
	t, err := f.submit(&formWrite{patch: patch, ifVersion: ifVersion, intent: intent, priv: priv})
	if err != nil {
		return 0, message.Patch{}, err
	}
	return f.Await(context.Background(), t)
}

type Ticket struct{ w *formWrite }

func (f *Form) Submit(patch message.Patch, ifVersion uint64, intent Intent) (Ticket, error) {
	return f.submit(&formWrite{patch: patch, ifVersion: ifVersion, intent: intent})
}

func (f *Form) submit(w *formWrite) (Ticket, error) {
	if err := f.q.Submit(w); err != nil {
		return Ticket{}, fmt.Errorf("%w: %w", ErrFormUnavailable, ErrFormClosed)
	}
	return Ticket{w: w}, nil
}

func (f *Form) Await(ctx context.Context, t Ticket) (uint64, message.Patch, error) {
	if t.w == nil {
		return 0, message.Patch{}, fmt.Errorf("await: no ticket")
	}
	for {
		tick := *f.tick.Load()
		if t.w.done.Load() {
			return t.w.result.version, t.w.result.applied, t.w.result.err
		}
		select {
		case <-tick:
		case <-ctx.Done():
			return 0, message.Patch{}, ctx.Err()
		}
	}
}

func (f *Form) OnCommit(fn func(Commit)) {
	for {
		old := f.sinks.Load()
		next := make([]func(Commit), len(*old), len(*old)+1)
		copy(next, *old)
		next = append(next, fn)
		if f.sinks.CompareAndSwap(old, &next) {
			return
		}
	}
}

func (f *Form) Close() {
	f.closed.Store(true)
	f.q.Close()
}

func (f *Form) CloseAndSettle() {
	f.closed.Store(true)
	f.q.CloseAndSettle()
	f.ckptGate.Lock()
	f.ckptGate.Unlock()
	f.ckpt.Wait()
}

func (f *Form) runBatch(batch []*formWrite) {
	stored := f.state.Load()
	published := stored
	var lastRecord uint64
	var events []Commit
	mustSync := false

	for _, w := range batch {
		next, res, record := f.reduceOne(published, w)
		w.result = res
		if next != nil {
			published = next
		}
		if record {
			lastRecord = next.version
			mustSync = mustSync || !w.unsynced
			events = append(events, Commit{Version: next.version, Patch: res.applied, Origin: w.origin})
		}
	}

	if published.present != stored.present {
		folded := *published
		folded.presentVersion = stored.presentVersion + 1
		published = &folded
	}
	for _, w := range batch {
		if w.result.err == nil {
			w.result.presentVersion = published.presentVersion
		}
	}
	if mustSync {
		started := time.Now()
		err := f.log.SyncThrough(lastRecord)
		figOtel.RecordSync(context.Background(), time.Since(started), len(events))
		if err != nil {
			if derr := f.log.DiscardFrom(events[0].Version); derr != nil {
				f.failed.Store(&formFailure{err: fmt.Errorf("%w: form sync failed (%v) and its records could not be taken back: %w", ErrFormUnavailable, err, derr)})
			}
			for _, w := range batch {
				if w.result.err == nil {
					w.result = formResult{err: fmt.Errorf("%w: form sync: %w", ErrFormUnavailable, err)}
				}
			}
			f.answer(batch)
			return
		}
	}
	if published != stored {
		f.state.Store(published)
	}
	f.emit(events)
	f.publish(events)
	f.answer(batch)
	if lastRecord != 0 {
		f.maybeCheckpoint()
	}
}

func (f *Form) reduceOne(st *formState, w *formWrite) (next *formState, res formResult, record bool) {
	if f.closed.Load() {
		return nil, formResult{err: fmt.Errorf("%w: %w", ErrFormUnavailable, ErrFormClosed)}, false
	}
	if fail := f.failed.Load(); fail != nil {
		return nil, formResult{err: fail.err}, false
	}
	if w.origin.Seq > 0 && w.origin.Seq <= st.seqs[w.origin.key()] {
		return nil, formResult{version: st.version, duplicate: true}, false
	}
	res = f.judge(st, w)
	if res.err == nil && res.present {
		moved := *st
		moved.present = res.nextPresent
		st = &moved
		next = st
	}
	if res.err != nil || res.applied.IsIdentity() {
		if w.origin.Seq == 0 {
			return next, res, false
		}
		return st.answered(w.origin), res, false
	}
	payload, err := json.Marshal(recordOf(res.applied, w.origin))
	if err != nil {
		return nil, formResult{err: err}, false
	}
	version, err := f.log.AppendPatch(payload)
	if err != nil {
		return nil, formResult{err: err}, false
	}
	next = &formState{snap: res.next, version: version, seqs: st.seqs, present: st.present, presentVersion: st.presentVersion}
	next = next.answered(w.origin)
	next.patches, next.trimmed, next.windowBytes = trimPatches(
		append(st.patches, VersionedPatch{Version: version, Patch: res.applied}), st.trimmed,
		st.windowBytes+int64(res.applied.ApproxBytes()))
	return next, formResult{version: version, applied: res.applied}, true
}

func (f *Form) judge(st *formState, w *formWrite) formResult {
	if f.sealed.Load() && !w.rename {
		return formResult{version: st.version, err: errSealed}
	}
	if w.ifVersion != 0 && st.version != w.ifVersion {
		return formResult{err: fmt.Errorf("%w: at version %d, not %d: re-read and retry",
			ErrFormMoved, st.version, w.ifVersion)}
	}
	if err := formguard.Check(st.snap, st.present, w.guards); err != nil {
		return formResult{version: st.version, err: err}
	}
	if !w.present.IsIdentity() {
		res := f.judgePatched(st, w)
		if res.err != nil {
			return res
		}
		if touchesWatermarkKeys(w.present) {
			return formResult{version: st.version, err: ErrReservedFormKey}
		}
		nextPresent, applied := st.present.ApplyEffective(w.present)
		res.present, res.nextPresent = !applied.IsIdentity(), nextPresent
		return res
	}
	return f.judgePatched(st, w)
}

func (f *Form) judgePatched(st *formState, w *formWrite) formResult {
	if f.presentOnly && !w.patch.IsIdentity() {
		return formResult{version: st.version, err: ErrPresentOnly}
	}
	if err := form.CheckWritable(w.patch, w.priv); err != nil {
		return formResult{version: st.version, err: err}
	}
	if touchesWatermarkKeys(w.patch) {
		return formResult{version: st.version, err: ErrReservedFormKey}
	}
	if w.intent == Assert {
		for _, ent := range w.patch.Entries() {
			if !ent.IsRemoval() {
				continue
			}
			k := ent.Key
			if !st.snap.Has(k) {
				return formResult{version: st.version,
					err: fmt.Errorf("remove %q: no such key", k)}
			}
		}
	}
	patch := w.patch
	if !w.priv {
		patch = form.RecordRetireRequest(st.snap, patch)
	}
	patch = models.RecordRoute(st.snap, patch)
	next, applied := st.snap.ApplyEffective(patch)
	if err := form.CheckKind(st.snap, next, false); err != nil {
		return formResult{version: st.version, err: err}
	}
	return formResult{version: st.version, applied: applied, next: next}
}

func (st *formState) answered(o Origin) *formState {
	if o.Seq == 0 {
		return st
	}
	next := *st
	next.seqs = make(map[string]uint64, len(st.seqs)+1)
	for k, v := range st.seqs {
		next.seqs[k] = v
	}
	next.seqs[o.key()] = o.Seq
	return &next
}

func (f *Form) answer(batch []*formWrite) {
	for _, w := range batch {
		w.done.Store(true)
	}
	next := make(chan struct{})
	old := f.tick.Swap(&next)
	close(*old)
}

func (f *Form) emit(events []Commit) {
	if len(events) == 0 {
		return
	}
	sinks := *f.sinks.Load()
	for _, ev := range events {
		for _, fn := range sinks {
			func() {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("form commit sink panicked", "err", r)
					}
				}()
				fn(ev)
			}()
		}
	}
}

var memFormPage atomic.Int64

func init() { memFormPage.Store(512) }

func SetMemFormPage(n int) { memFormPage.Store(int64(n)) }

type memPage struct {
	base        form.Snapshot
	baseVersion uint64
	baseSeqs    map[string]uint64
	patches     [][]byte
}

func (p *memPage) top() uint64 { return p.baseVersion + uint64(len(p.patches)) }

type memLogState struct {
	sealed *memPage
	live   *memPage
}

func (s *memLogState) floorVersion() uint64 {
	if s.sealed != nil {
		return s.sealed.baseVersion
	}
	return s.live.baseVersion
}

type MemFormLog struct {
	state atomic.Pointer[memLogState]

	writing atomic.Bool

	testHold func()
}

var ErrBelowFloor = fmt.Errorf("form log: the requested range starts below the retained floor")

func (m *MemFormLog) load() *memLogState {
	if st := m.state.Load(); st != nil {
		return st
	}
	return &memLogState{live: &memPage{}}
}

func (m *MemFormLog) Base() FormBase {
	st := m.load()
	p := st.live
	if st.sealed != nil {
		p = st.sealed
	}
	return FormBase{Snapshot: p.base, Version: p.baseVersion, Seqs: p.baseSeqs}
}

func (m *MemFormLog) Floor() uint64 { return m.load().floorVersion() }

func (m *MemFormLog) AppendPatch(payload []byte) (uint64, error) {
	if !m.writing.CompareAndSwap(false, true) {
		return 0, fmt.Errorf("mem form log: a second concurrent AppendPatch. This log " +
			"is lock-free on the strength of a SINGLE-WRITER contract -- appends come " +
			"from Form.runBatch, the actor's one drainer -- and that contract has been " +
			"broken by the caller")
	}
	defer m.writing.Store(false)
	if m.testHold != nil {
		m.testHold()
	}
	old := m.load()

	live := &memPage{
		base:        old.live.base,
		baseVersion: old.live.baseVersion,
		baseSeqs:    old.live.baseSeqs,
		patches:     append(append(make([][]byte, 0, len(old.live.patches)+1), old.live.patches...), append([]byte(nil), payload...)),
	}
	next := &memLogState{sealed: old.sealed, live: live}

	if page := int(memFormPage.Load()); page > 0 && len(live.patches) >= page {
		snap, seqs, err := replayPage(live)
		if err != nil {
			return 0, err
		}
		next = &memLogState{
			sealed: live,
			live:   &memPage{base: snap, baseVersion: live.top(), baseSeqs: seqs},
		}
	}
	m.state.Store(next)
	return live.top(), nil
}

func replayPage(p *memPage) (form.Snapshot, map[string]uint64, error) {
	snap := p.base
	seqs := make(map[string]uint64, len(p.baseSeqs))
	for k, v := range p.baseSeqs {
		seqs[k] = v
	}
	for _, payload := range p.patches {
		var rec formRecord
		if err := json.Unmarshal(payload, &rec); err != nil {
			return form.Snapshot{}, nil, fmt.Errorf("mem form log: replay page: %w", err)
		}
		snap = snap.Apply(rec.Patch)
		if k := rec.origin().key(); rec.Seq > seqs[k] {
			seqs[k] = rec.Seq
		}
	}
	return snap, seqs, nil
}

func (m *MemFormLog) SyncThrough(uint64) error { return nil }

func (m *MemFormLog) DiscardFrom(index uint64) error {
	old := m.load()
	if index <= old.live.baseVersion || index > old.live.top() {
		return fmt.Errorf("mem form log: cannot discard from %d (live page %d..%d)", index, old.live.baseVersion+1, old.live.top())
	}
	keep := index - old.live.baseVersion - 1
	live := &memPage{base: old.live.base, baseVersion: old.live.baseVersion, baseSeqs: old.live.baseSeqs, patches: append([][]byte(nil), old.live.patches[:keep]...)}
	m.state.Store(&memLogState{sealed: old.sealed, live: live})
	return nil
}

func (m *MemFormLog) RangePatches(from, upTo uint64, fn func(uint64, []byte) error) error {
	st := m.load()
	floor := st.floorVersion()
	if from < 1 {
		from = floor + 1
	}
	if from <= floor {
		return ErrBelowFloor
	}
	for _, p := range []*memPage{st.sealed, st.live} {
		if p == nil {
			continue
		}
		for i, payload := range p.patches {
			v := p.baseVersion + uint64(i) + 1
			if v < from {
				continue
			}
			if upTo > 0 && v > upTo {
				return nil
			}
			if err := fn(v, payload); err != nil {
				return err
			}
		}
	}
	return nil
}

func NewMemForm() *Form {
	f, err := OpenForm(&MemFormLog{})
	if err != nil {
		panic(err)
	}
	return f
}

type xwalFormLog struct {
	backend *XwalBackend
	ariaID  string
	base    uint64
}

func (l *xwalFormLog) Base() FormBase {
	l.base = 0
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return FormBase{}
	}
	defer xw.Close()
	_, last, _ := xw.ChannelBounds(chanForm)
	if last == 0 {
		return FormBase{}
	}
	var out FormBase
	header, segBase, err := xw.SegmentHeaderAt(chanForm, last)
	if err == nil && segBase > 1 && len(header) > 0 {
		if snap, seqs, err := decodeFormWatermark(header); err == nil {
			out = FormBase{Snapshot: snap, Version: segBase - 1, Seqs: seqs}
		}
	}
	c, ok := newestCheckpoint(l.checkpointDir(), last, func(v uint64) (uint32, error) {
		rec, err := xw.ReadAt(chanForm, v)
		if err != nil {
			return 0, err
		}
		return payloadCRC(rec.Payload), nil
	})
	if ok && c.Version > out.Version {
		if snap, seqs, err := decodeFormWatermark(c.body); err == nil {
			out = FormBase{Snapshot: snap, Version: c.Version, Seqs: seqs}
		}
	}
	l.base = out.Version
	return out
}

func (l *xwalFormLog) checkpointDir() string {
	return checkpointDirOf(l.backend.store.root, l.ariaID)
}

func (l *xwalFormLog) WriteCheckpoint(version uint64, recordCRC uint32, body []byte) error {
	return writeCheckpointFile(l.checkpointDir(), version, recordCRC, body)
}

func (l *xwalFormLog) RecordCRC(version uint64) (uint32, error) {
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return 0, err
	}
	defer xw.Close()
	rec, err := xw.ReadAt(chanForm, version)
	if err != nil {
		return 0, err
	}
	return payloadCRC(rec.Payload), nil
}

func (l *xwalFormLog) ReadCheckpoint(version uint64) (formCheckpoint, error) {
	return readCheckpointFile(filepath.Join(l.checkpointDir(), checkpointName(version)))
}

func (l *xwalFormLog) CheckpointVersions() []uint64 { return checkpointVersions(l.checkpointDir()) }

func (l *xwalFormLog) RemoveCheckpoint(version uint64) error {
	return removeCheckpointFile(l.checkpointDir(), version)
}

func (l *xwalFormLog) Floor() uint64 {
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return 0
	}
	defer xw.Close()
	return xw.ChannelFloor(chanForm)
}

func (l *xwalFormLog) StateAt(version uint64) (form.Snapshot, error) {
	if version == 0 {
		return form.Snapshot{}, nil
	}
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return form.Snapshot{}, err
	}
	defer xw.Close()
	raw, err := xw.StateAt(chanForm, version)
	if err != nil {
		return form.Snapshot{}, err
	}
	snap, _, err := decodeFormWatermark(raw)
	return snap, err
}

func (l *xwalFormLog) AppendPatch(payload []byte) (uint64, error) {
	return l.backend.store.trunks.Append(l.ariaID, chanForm, 0, payload, nil)
}

func (l *xwalFormLog) DiscardFrom(index uint64) error {
	return l.backend.store.trunks.DiscardFrom(l.ariaID, chanForm, index)
}

func (l *xwalFormLog) SyncThrough(index uint64) error {
	return l.backend.store.syncChannel(l.ariaID, chanForm, index)
}

func (l *xwalFormLog) RangePatches(from, upTo uint64, fn func(uint64, []byte) error) error {
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return err
	}
	defer xw.Close()
	first, last, _ := xw.ChannelBounds(chanForm)
	if first == 0 && last > 0 {
		first = 1
	}
	if from == 0 && l.base > 0 {
		from = l.base + 1
	}
	if from > first {
		first = from
	}
	if upTo > 0 && upTo < last {
		last = upTo
	}
	for lt := first; lt >= 1 && lt <= last; lt++ {
		rec, err := xw.ReadAt(chanForm, lt)
		if err != nil {
			return err
		}
		if err := fn(lt, rec.Payload); err != nil {
			return err
		}
	}
	return nil
}

func FormLingerForTest() time.Duration { return time.Duration(formLinger.Load()) }

func PatchWindowForTest() int { return int(patchWindow.Load()) }
