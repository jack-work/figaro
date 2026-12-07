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
	"github.com/jack-work/figaro/internal/actor"
	figOtel "github.com/jack-work/figaro/internal/otel"
)

// Form is an aria's state, and the only writer of the channel that holds it.
type Form struct {
	log   FormLog
	q     *actor.Lazy[*formWrite]
	state atomic.Pointer[formState]

	// tick is the broadcast, closed and replaced after every batch. Completion
	// is per submission (formWrite.done), never a watermark: tickets are handed
	// out before the queue is entered, so a high ticket can land in an earlier
	// batch than a low one.
	tick atomic.Pointer[chan struct{}]

	// sinks is an immutable slice behind a pointer, so emitting takes no lock.
	sinks atomic.Pointer[[]func(Commit)]
	// sealed is rebuilt from the published state at open, so a dead form stays
	// dead across a restart.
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
}

type formFailure struct{ err error }

// formState is one published version. patches are kept because the projection
// renders each at the record it landed on, which a folded snapshot cannot say.
type formState struct {
	snap        form.Snapshot
	version     uint64
	patches     []VersionedPatch
	windowBytes int64
	// trimmed is the highest version dropped from patches, 0 if none. It is
	// explicit because an identity patch appends no record, so a gap below the
	// first kept patch is not a trim.
	trimmed uint64
	seqs    map[string]uint64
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
	result    formResult
	done      atomic.Bool
}

type FormWrite struct {
	Patch     message.Patch
	IfVersion uint64
	Intent    Intent
	Origin    Origin
}

type FormVerdict struct {
	Version   uint64
	Applied   message.Patch
	Duplicate bool
}

// Intent says what a removal means: the one place a command and its event may
// disagree about legality.
type Intent uint8

const (
	// Ensure: the caller wants the key absent, whether or not it was there.
	Ensure Intent = iota
	// Assert: removing a key that is not there is a refusal; the caller's model
	// of the world is wrong and telling it so is more useful than agreeing.
	Assert
)

type formResult struct {
	version uint64
	// applied is what the writer committed after reducing against the
	// published state: the keys that really changed.
	applied   message.Patch
	next      form.Snapshot
	err       error
	duplicate bool
}

// FormLog is the durable half: append-only patch payloads indexed from 1.
type FormLog interface {
	// AppendPatch returns the index the payload landed at.
	AppendPatch(payload []byte) (uint64, error)
	// SyncThrough runs between a batch's appends and its publish: one sync
	// covers the batch, durable before visible.
	SyncThrough(index uint64) error
	// RangePatches visits records in index order from `from` (1 or 0 is the
	// beginning) through `upTo` (0 is the end), starting at the range rather
	// than at record 1.
	RangePatches(from, upTo uint64, fn func(index uint64, payload []byte) error) error
	DiscardFrom(index uint64) error
}

// FormBaseLog has a floor and a base to start from below it: Floor says where
// answering stops, Base what to start from instead, so a reader below the
// floor is reseeded from memory rather than sent over the wire.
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

// OpenForm replays the log (the cold cost); afterwards every read is an atomic load.
func OpenForm(log FormLog) (*Form, error) {
	st := &formState{}
	// A paged log is opened from its base, not record 1, which may no longer
	// exist; trimmed records that a read under the base is told no rather than
	// answered short.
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

// formBatch caps one drain so a burst on one form cannot hold figwal's
// per-lineage lock against every other node forked from the same root.
const formBatch = 64

// patchWindow bounds the DECODED patch history a form keeps resident, and
// patchSlack is how far past it the array may run before it is copied down.
var (
	patchWindow      atomic.Int64
	patchWindowBytes atomic.Int64
	patchSlack       = 256
)

func init() {
	patchWindow.Store(2048)
	patchWindowBytes.Store(256 << 10)
}

// SetPatchWindow: zero or negative retains everything.
func SetPatchWindow(n int) { patchWindow.Store(int64(n)) }

func SetPatchWindowBytes(n int64) { patchWindowBytes.Store(n) }

// formLinger is package level so the daemon sets it once before any form
// opens; already-open forms keep the old value.
var formLinger atomic.Int64

func init() { formLinger.Store(int64(2 * time.Second)) }

// SetFormLinger: call before opening forms.
func SetFormLinger(d time.Duration) {
	if d < 0 {
		d = 0
	}
	formLinger.Store(int64(d))
}

// Snapshot is lock-free.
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

// PatchesBetween returns (after, upTo] as a view on the published array: no copy.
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
		fromLog, err := f.patchesFromLog(after, coldEnd)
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

// Base is the oldest state this form can be reseeded from without the wire;
// for a durable form, the zero snapshot at version 0.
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

// The cold path; allocates.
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
		return nil, fmt.Errorf("%w: %w", ErrBelowFloor, err)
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

// ApplyEffect also returns what actually landed after the writer reduced the
// patch against the published state.
func (f *Form) ApplyEffect(patch message.Patch, ifVersion uint64) (uint64, message.Patch, error) {
	return f.ApplyEffectIntent(patch, ifVersion, Ensure)
}

// ApplyEffectIntent: under Assert a removal of a missing key is refused rather
// than reduced away.
func (f *Form) ApplyEffectIntent(patch message.Patch, ifVersion uint64, intent Intent) (uint64, message.Patch, error) {
	return f.applyEffect(patch, ifVersion, intent, false)
}

// ApplyEffectPrivileged may touch system-managed keys. There is no wire field
// for this and there must never be one: privilege is a property of the call site.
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
	if in.Origin.Seq > 0 && (in.Intent == Assert || in.IfVersion != 0) {
		return FormVerdict{}, ErrSeqConditional
	}
	t, err := f.submit(&formWrite{patch: in.Patch, ifVersion: in.IfVersion, intent: in.Intent, origin: in.Origin})
	if err != nil {
		return FormVerdict{}, err
	}
	version, applied, err := f.Await(context.Background(), t)
	return FormVerdict{Version: version, Applied: applied, Duplicate: t.w.result.duplicate}, err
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

// Ticket: Await it or drop it, the write lands either way.
type Ticket struct{ w *formWrite }

// Submit queues without waiting: a caller that does not need the version
// never parks a goroutine.
func (f *Form) Submit(patch message.Patch, ifVersion uint64, intent Intent) (Ticket, error) {
	return f.submit(&formWrite{patch: patch, ifVersion: ifVersion, intent: intent})
}

// submit: privilege never reaches the public Submit; a caller that may write
// harness keys says so by call site, not by argument.
func (f *Form) submit(w *formWrite) (Ticket, error) {
	if err := f.q.Submit(w); err != nil {
		return Ticket{}, fmt.Errorf("%w: %w", ErrFormUnavailable, ErrFormClosed)
	}
	return Ticket{w: w}, nil
}

// Await parks the caller's own goroutine; one broadcast serves every waiter,
// no goroutine or channel per call.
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

// OnCommit sinks run after the append and the publish, never before, so an
// observer never sees state that would not survive a restart.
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

// Close refuses further writes rather than dropping them. Idempotent:
// eviction and a delete can both reach the same form.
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

// runBatch: reduce each submission against a running state, append, one sync
// for the batch, publish, then answer and emit.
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

	if mustSync {
		started := time.Now()
		err := f.log.SyncThrough(lastRecord)
		// Records, not writes: a batch in which one patch changed anything
		// writes one record, and the instrument must count what the sync covered.
		figOtel.RecordSync(context.Background(), time.Since(started), len(events))
		if err != nil {
			// Without durability the writes did not happen: every write in the
			// batch is rejected and the state stands.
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
	// Emit before answering: a caller returning from Apply may assume the delta
	// reached the sinks. A sink must hand off and return.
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
	if res.err != nil || res.applied.IsIdentity() {
		if w.origin.Seq == 0 {
			return nil, res, false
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
	next = &formState{snap: res.next, version: version, seqs: st.seqs}
	next = next.answered(w.origin)
	// Append to the shared backing array: safe with exactly one drainer, since
	// a published state holds its own slice length and a later append either
	// writes past it or reallocates.
	next.patches, next.trimmed, next.windowBytes = trimPatches(
		append(st.patches, VersionedPatch{Version: version, Patch: res.applied}), st.trimmed,
		st.windowBytes+int64(res.applied.ApproxBytes()))
	return next, formResult{version: version, applied: res.applied}, true
}

func (f *Form) judge(st *formState, w *formWrite) formResult {
	// A tombstone is final. The one write allowed past it is the tombstone
	// itself, which Tombstone makes idempotent rather than repeatable.
	if f.sealed.Load() && !w.rename {
		return formResult{version: st.version, err: errSealed}
	}
	if w.ifVersion != 0 && st.version != w.ifVersion {
		return formResult{err: fmt.Errorf("%w: at version %d, not %d: re-read and retry",
			ErrFormMoved, st.version, w.ifVersion)}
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

// emit runs after the publish, never before; a sink that panics must not take
// the drainer with it.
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

// memFormPage is the floor in raw records, one tier under the decoded window
// patchWindow bounds; read the two together.
var memFormPage atomic.Int64

func init() { memFormPage.Store(512) }

// SetMemFormPage: zero or negative retains everything.
func SetMemFormPage(n int) { memFormPage.Store(int64(n)) }

// memPage answers for any version above its base without consulting anything else.
type memPage struct {
	base        form.Snapshot // the state as of baseVersion
	baseVersion uint64
	baseSeqs    map[string]uint64
	patches     [][]byte // absolute versions baseVersion+1 .. baseVersion+len
}

func (p *memPage) top() uint64 { return p.baseVersion + uint64(len(p.patches)) }

// memLogState is published as one immutable value so a reader takes no lock
// and never sees a half-rotated log.
type memLogState struct {
	// sealed is the predecessor, kept until live alone satisfies the floor.
	sealed *memPage
	live   *memPage
}

// floorVersion: a read at or below it is answered from a base snapshot instead.
func (s *memLogState) floorVersion() uint64 {
	if s.sealed != nil {
		return s.sealed.baseVersion
	}
	return s.live.baseVersion
}

// MemFormLog holds a form's records in memory and is paged: appends land on
// the live page; when it fills, the state is snapshot and a fresh page opens
// on it; the predecessor is held until the live page alone satisfies the
// floor. Resident history is always in [page, 2*page) records plus two
// snapshots, and a reader that falls off the end is reseeded from the base
// rather than sent over the wire.
//
// Single writer by construction (AppendPatch is reached only from runBatch,
// the actor's one drainer); readers are not.
type MemFormLog struct {
	state atomic.Pointer[memLogState]

	// writing detects a second concurrent writer: the lock removal rests on
	// the single-writer contract, so a break must be reported.
	writing atomic.Bool

	// testHold parks a writer inside the critical region so a test can overlap
	// two appends; nil in production.
	testHold func()
}

// ErrBelowFloor: a range starting under the floor cannot be served from
// patches, and a short answer would read as a legitimate gap. Base() is the cure.
var ErrBelowFloor = fmt.Errorf("form log: the requested range starts below the retained floor")

func (m *MemFormLog) load() *memLogState {
	if st := m.state.Load(); st != nil {
		return st
	}
	return &memLogState{live: &memPage{}}
}

// Base: a reader below Floor() starts here and replays forward.
func (m *MemFormLog) Base() FormBase {
	st := m.load()
	p := st.live
	if st.sealed != nil {
		p = st.sealed
	}
	return FormBase{Snapshot: p.base, Version: p.baseVersion, Seqs: p.baseSeqs}
}

// Floor is the oldest version a patch is still held for.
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

	// Rotate: the predecessor is dropped only when the page replacing it can
	// carry the floor on its own.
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

// replayPage runs once per rotation: the amortized cost of the bound.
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

// SyncThrough is a no-op: memory is as durable as this log gets.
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

// RangePatches takes no lock: it walks one published state, and a concurrent
// append publishes a successor this call does not see, a consistent older
// history rather than a torn newer one. Below the floor it returns
// ErrBelowFloor rather than answering short.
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
		panic(err) // a memory log cannot fail to replay nothing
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
		first = from // start AT the range, not at the beginning of history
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
