package store

// XwalBackend memoizes one log per (aria, channel) and never caches
// *xwal.XWAL handles: every read and write opens a fresh one through trunks,
// which serialize against Fork/Promote inside figwal. A Fork does not
// invalidate the row cache (bytes on disk are append-only) and a Promote is
// cosmetic.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jack-work/figaro/internal/progress"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/figwal/segment"
	fwtree "github.com/jack-work/figaro/figwal/tree"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/mark"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/topo"
)

var _ Backend = (*XwalBackend)(nil)

var ErrClosed = xwal.ErrClosed

var ErrUnreadMarker = xwal.ErrUnreadMarker

type XwalBackend struct {
	live         string
	runtimeNames RuntimeNamesReport
	closed       atomic.Bool
	goingCleared atomic.Pointer[func(string)]
	feed         atomic.Pointer[TopologyFeed]

	rolesMu       sync.Mutex
	roles         roleIndex
	roleScanFault map[string]error

	root       string
	store      *XwalStore
	migratedAt map[string]uint64
	moves      *Moves
	mu         sync.Mutex
	open       map[string]*ariaHandle
	forms      map[string]*Form
	metas      map[string]*metaCache

	modelsMu  sync.Mutex
	reserved  map[string]*Form
	legacy    map[string]*Form
	histories *legacyHistories

	studyFolder atomic.Pointer[StudyFolder]

	studiersFolded bool
	buriedState    atomic.Int32
	lastFold       LibrettosOut
	// lastTS is aria id -> newest record timestamp, memoized.
	lastTS map[string]int64

	// ttl holds only nodes carrying system.ttl; nil until the first read seeds
	// it from the sidecars. Its own lock: the sweep reads it on a ticker and
	// must not queue behind a cold node open holding b.mu.
	ttlMu  sync.Mutex
	ttl    map[string]TTLEntry
	access map[string]int64
	reaped map[string]ReapedEntry

	reapedUnder map[string]map[string]bool

	buried   map[string]bool
	onReaped []func()
	encoders translatorEncoders

	// labels is never invalidated for a stump: its id is the hash of content
	// containing the label, and a stump cannot be patched.
	labels map[string]outfitLabel
	// touched is when each aria's caches were last used; they are pure cost
	// once an aria has no agent.
	touched map[string]time.Time

	// irWindow: 0 retains everything. Translation caches are not windowed:
	// their payload is the request body, so the wire form must be complete.
	irWindow int
	irBudget int
	// irTree is the decoded-IR residency shared by every aria: one budget, one
	// eviction order; a child's prefix lives in its ancestor's node.
	irTree  *fwtree.Budget
	irCache *fwtree.Cache[arialog.Entry[message.Message]]

	// transTree is the translations' shared budget; one cache per provider,
	// each with a node per aria.
	transTree   *fwtree.Budget
	transCaches map[string]*fwtree.Cache[arialog.Entry[[]json.RawMessage]]

	// transBudget: the payload is the provider's wire form, so the estimate is
	// the bytes themselves.
	transBudget int

	refusedCorrupt sync.Map

	checkChannel func(node, channel string) error
	checkMu      sync.Mutex
	checking     map[string]*channelCheck
	readable     map[string]map[string]bool

	entryRemoving        func(source, studier string)
	scanningDeclarations func()
	removeStage          func(id, stage string)
	going                atomic.Pointer[map[string]int]
	sealedAtScan         atomic.Pointer[sealsFound]
	heldWarned           atomic.Pointer[string]
	studyLanded          func(observer, source string)
	studyRegistered      func(observer, source string)
	doubt                atomic.Pointer[studyDoubt]
	bearing              atomic.Pointer[map[string]int]
	stepsRun             bool
	formSealing          func(id string)
	declarationsScanned  func()
	blindWarned          atomic.Pointer[blindWarning]
	foldAt               func(point string)
	wrapPresent          func(*presentFile) PresentStore
}

type channelCheck struct {
	done chan struct{}
	err  error
}

// Residency defaults: decoded-estimate budgets. irWindow stays 0, so bytes
// bind rather than an accidental row count.
const (
	DefaultIRBudgetBytes          = 1 << 20
	DefaultTranslationBudgetBytes = 4 << 20

	// DefaultIRTreeBytes is for the whole process, not per aria: any single
	// aria may hold far more than the per-aria figure, all of them together may not.
	DefaultIRTreeBytes = 32 << 20

	// DefaultTransTreeBytes: the same shape for translations.
	DefaultTransTreeBytes = 32 << 20
)

// irEntrySize estimates retained bytes as encoded size times decode inflation.
func irEntrySize(e arialog.Entry[message.Message]) int {
	if e.EncodedBytes > 0 {
		return e.EncodedBytes * irDecodeNum / irDecodeDenom
	}
	n := 0
	for _, c := range e.Payload.Content {
		n += len(c.Text) + len(c.Data)
	}
	return n * irDecodeNum / irDecodeDenom
}

// Decoded IR runs 27/20 of its wire bytes.
const (
	irDecodeNum   = 27 // 27/20 = 1.35
	irDecodeDenom = 20
)

// transEntrySize: the payload is the provider's wire form, so its encoded
// size is the bytes themselves plus the []json.RawMessage headers.
func transEntrySize(e arialog.Entry[[]json.RawMessage]) int {
	n := 0
	for _, raw := range e.Payload {
		n += len(raw) + 16
	}
	return n
}

type ariaHandle struct {
	ir          *treeLog[message.Message]
	trans       map[string]*treeLog[[]json.RawMessage]
	studySealed atomic.Uint64
	studyStall  atomic.Pointer[studyStall]
}

type studyStall struct {
	at    uint64
	count int
}

type metaCache struct {
	mu    sync.Mutex // writers only: file write then publish, in that order
	state atomic.Pointer[metaState]
}

// metaState is immutable once published. A nil Value means the sidecar is
// absent, which is different from not having looked.
type metaState struct{ Value *AriaMeta }

// loadOnce publishes the sidecar with no lock held: a reader racing a SetMeta
// loses the CAS, so a file read taken before a write can never overwrite the
// value that write published.
func (c *metaCache) loadOnce(path string) (*metaState, error) {
	if st := c.state.Load(); st != nil {
		return st, nil
	}
	value, err := readJSON[AriaMeta](path)
	if err != nil {
		return nil, err
	}
	fresh := &metaState{Value: value}
	if !c.state.CompareAndSwap(nil, fresh) {
		return c.state.Load(), nil
	}
	return fresh, nil
}

type BackendOption func(*XwalBackend)

func DelayingSyncs(before func(aria string)) BackendOption {
	return func(b *XwalBackend) { b.store.syncs.before = before }
}

// segmentSize <= 0 takes the configured default.
func NewXwalBackend(root string, segmentSize int, opts ...BackendOption) (*XwalBackend, error) {
	b, err := runOpenSteps(root, segmentSize, "")
	if err != nil {
		return nil, err
	}
	for _, o := range opts {
		o(b)
	}
	return b, nil
}

func runOpenSteps(root string, segmentSize int, live string) (*XwalBackend, error) {
	return runOpenStepsWatched(root, segmentSize, live, nil)
}

func runOpenStepsWatched(root string, segmentSize int, live string, foldAt func(point string)) (*XwalBackend, error) {
	b, err := openXwalBackend(root, segmentSize, live != "")
	if err != nil {
		return nil, err
	}
	b.live = live
	b.foldAt = foldAt
	defer trimSegmentCacheWhileOpening()()
	if len(b.store.trunks.ListLight()) > 0 {
		b.doubtAllStudiers()
	}
	for _, step := range []struct {
		stage string
		run   func() error
	}{
		{"opening the store: folding studier sets", b.foldStudierSetsAtOpen},
		{"opening the store: runtime names", b.migrateRuntimeNamesAtOpen},
		{"opening the store: quotas", b.mirrorQuotasAtOpen},
		{"opening the store: form migrations", b.runFormMigrationsAtOpen},
		{"opening the store: what the migrations wrote", b.loadMigrated},
		{"opening the store: folding librettos", b.foldLibrettosAtOpen},
		{"opening the store: finishing sealed deletes", b.finishSealedDeletesAtOpen},
		{"opening the store: reconciling folded studier sets", b.reconcileFoldedStudierSetsAtOpen},
	} {
		progress.Enter(step.stage)
		start := time.Now()
		if err := step.run(); err != nil {
			b.Close()
			return nil, err
		}
		if took := time.Since(start); took >= time.Second {
			slog.Info(step.stage, "took_ms", took.Milliseconds())
		}
	}
	if err := b.inheritForkWatermarksAtOpen(); err != nil {
		b.Close()
		return nil, err
	}
	b.stepsRun = true
	return b, nil
}

const openingTrimEvery = 250 * time.Millisecond

func trimSegmentCacheWhileOpening() (stop func()) {
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(openingTrimEvery)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if segment.CachedBytes() > segment.CacheBudget() {
					SweepSegmentCache(0)
				}
			}
		}
	}()
	return func() { close(done); <-ended }
}

func openXwalBackend(root string, segmentSize int, runnersCopy bool) (*XwalBackend, error) {
	st, err := openXwalStore(root, segmentSize, runnersCopy)
	if err != nil {
		return nil, err
	}
	moves, err := OpenMoves(root)
	if err != nil {
		st.Close()
		return nil, err
	}
	b := &XwalBackend{
		root:        root,
		store:       st,
		moves:       moves,
		open:        map[string]*ariaHandle{},
		forms:       map[string]*Form{},
		metas:       map[string]*metaCache{},
		touched:     map[string]time.Time{},
		irBudget:    DefaultIRBudgetBytes,
		irTree:      fwtree.NewBudget(DefaultIRTreeBytes),
		transTree:   fwtree.NewBudget(DefaultTransTreeBytes),
		transCaches: map[string]*fwtree.Cache[arialog.Entry[[]json.RawMessage]]{},
		transBudget: DefaultTranslationBudgetBytes,
		checking:    map[string]*channelCheck{},
		readable:    map[string]map[string]bool{},
	}
	b.checkChannel = b.unreadableChannel
	st.trunks.OnMarkerRead(b.noteLateRole)
	// One cache, a node per aria: that is what makes a fork's prefix its
	// ancestor's runs rather than a copy.
	b.irCache = NewIRCache[message.Message](b.irTree, func(node string) arialog.Log[message.Message] {
		return newXwalLog[message.Message](b.store, node, chanIR, true)
	}, irEntrySize, irKey[message.Message])
	return b, nil
}

// Normalize runs deferred topology work now.
func (b *XwalBackend) Normalize(dryRun bool) (NormalizeReport, error) {
	return b.store.Normalize(dryRun)
}

func (b *XwalBackend) TopologyDirty() bool { return b.store.TopologyDirty() }

func (b *XwalBackend) CleanTopology(dryRun bool) ([]topo.Stale, error) {
	return b.store.cleanBeside(dryRun, b.goingNow)
}

func (b *XwalBackend) Store() *XwalStore { return b.store }

func (b *XwalBackend) BatchSyncForTest(wrap func(sync func() error) error) {
	b.store.trunks.BatchSyncForTest(wrap)
}

func (b *XwalBackend) handle(id string) (*ariaHandle, error) {
	if b.closed.Load() {
		return nil, ErrClosed
	}
	b.mu.Lock()
	b.touchLocked(id)
	h := b.open[id]
	b.mu.Unlock()
	if h != nil {
		return h, nil
	}
	start := time.Now()
	if err := b.refuseUnreadableChannel(id, chanIR); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if h := b.open[id]; h != nil {
		return h, nil
	}
	h = &ariaHandle{
		ir: newTreeLog[message.Message](
			newXwalLog[message.Message](b.store, id, chanIR, true),
			id, b.irCache, irEntrySize, irKey[message.Message],
			func() []fwtree.Ref { return b.store.Lineage(id) }).
			withNodeOpener(func(node string) arialog.Log[message.Message] {
				return newXwalLog[message.Message](b.store, node, chanIR, true)
			}).seedingTail(),
		trans: map[string]*treeLog[[]json.RawMessage]{},
	}
	b.open[id] = h
	figOtel.RecordStoreOpen(context.Background(), time.Since(start))
	return h, nil
}

func (b *XwalBackend) refuseUnreadableChannel(node, channel string) error {
	err := b.checkChannelOnce(node, channel)
	var cf *segment.CorruptFrameError
	if !errors.As(err, &cf) {
		return err
	}
	if _, seen := b.refusedCorrupt.LoadOrStore(node+"\x00"+channel, true); !seen {
		slog.Error("store: figaro refused: a corrupt frame has valid records after it",
			"figaro", node, "channel", channel, "offset", cf.Offset, "err", err,
			"see", "figaro doctor quarantine ls")
	}
	return fmt.Errorf("%w; the figaro stays closed: `figaro doctor quarantine ls` lists it and says whether `figaro doctor quarantine release %s --at %d --channel %s` may cut it there",
		err, node, cf.Offset, channel)
}

func (b *XwalBackend) checkChannelOnce(node, channel string) error {
	key := node + "\x00" + channel
	b.checkMu.Lock()
	if b.readable[node][channel] {
		b.checkMu.Unlock()
		return nil
	}
	if c := b.checking[key]; c != nil {
		b.checkMu.Unlock()
		<-c.done
		return c.err
	}
	c := &channelCheck{done: make(chan struct{})}
	b.checking[key] = c
	b.checkMu.Unlock()

	c.err = errCheckPanicked
	defer b.settleCheck(node, channel, c)
	c.err = b.checkChannel(node, channel)
	return c.err
}

var errCheckPanicked = errors.New("store: checking the channel panicked")

func (b *XwalBackend) settleCheck(node, channel string, c *channelCheck) {
	b.checkMu.Lock()
	delete(b.checking, node+"\x00"+channel)
	if c.err == nil {
		if b.readable[node] == nil {
			b.readable[node] = map[string]bool{}
		}
		b.readable[node][channel] = true
	}
	b.checkMu.Unlock()
	close(c.done)
}

func (b *XwalBackend) forgetReadable(node string) {
	b.checkMu.Lock()
	delete(b.readable, node)
	b.checkMu.Unlock()
}

func (b *XwalBackend) unreadableChannel(node, channel string) error {
	xw, err := b.store.openNode(node)
	if err != nil {
		return fmt.Errorf("%s: %w", node, err)
	}
	defer xw.Close()
	if err := xw.OpenChannel(channel); err != nil {
		return fmt.Errorf("%s %s: %w", node, channel, err)
	}
	if err := b.store.trunks.CheckLineage(node, channel); err != nil {
		return fmt.Errorf("%s %s: %w", node, channel, err)
	}
	return nil
}

func (b *XwalBackend) OpenNode(node string) arialog.Log[message.Message] {
	return newXwalLog[message.Message](b.store, node, chanIR, true)
}

func (b *XwalBackend) OpenFigIR(ariaID string) (arialog.Log[message.Message], error) {
	h, err := b.handle(ariaID)
	if err != nil {
		return nil, err
	}
	// Reading the content is where a trailing sidecar is caught up.
	b.healMeta(ariaID, h.ir)
	return &figIRLog{Log: h.ir, backend: b, ariaID: ariaID}, nil
}

func (b *XwalBackend) CloseOpenToolCalls(ariaID string) (int, error) {
	lg, err := b.OpenFigIR(ariaID)
	if err != nil {
		return 0, err
	}
	guard, ok := lg.(*figIRLog)
	if !ok {
		return 0, fmt.Errorf("store: aria %s IR log is not guarded", ariaID)
	}
	return guard.CloseOpenToolCalls()
}

const translationPrefix = "translations-v2/"

func transChannel(provider string) string { return translationPrefix + provider }

func (b *XwalBackend) OpenTranslator(ariaID, providerName string) (arialog.Log[[]json.RawMessage], error) {
	return b.openRowLog(ariaID, providerName, transChannel(providerName))
}

const studyRowsKey = "/" + chanUI

func (b *XwalBackend) OpenStudyDeltas(ariaID string) (arialog.Log[[]json.RawMessage], error) {
	return b.openRowLog(ariaID, studyRowsKey, chanUI)
}

var ErrStudyRowBehind = errors.New("study row: a later record already has its row")

func (b *XwalBackend) PutStudyRow(ariaID string, lt uint64, row json.RawMessage) error {
	log, err := b.OpenStudyDeltas(ariaID)
	if err != nil {
		return err
	}
	_, err = log.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: lt, Payload: []json.RawMessage{row}})
	if !errors.Is(err, xwal.ErrNotNew) {
		return err
	}
	if _, ok := log.Lookup(lt); ok {
		return nil
	}
	return fmt.Errorf("%w: record %d", ErrStudyRowBehind, lt)
}

func (b *XwalBackend) StudySealedThrough(ariaID string) uint64 {
	sealed := uint64(0)
	if h, err := b.handle(ariaID); err == nil {
		sealed = h.studySealed.Load()
	}
	log, err := b.OpenStudyDeltas(ariaID)
	if err != nil {
		return sealed
	}
	if tail, ok := rowTail(log); ok {
		sealed = max(sealed, tail.FigaroLT)
	}
	return sealed
}

func (b *XwalBackend) NoteStudyStall(ariaID string, at uint64) int {
	h, err := b.handle(ariaID)
	if err != nil {
		return 0
	}
	for {
		cur := h.studyStall.Load()
		next := &studyStall{at: at, count: 1}
		if cur != nil && cur.at == at {
			next.count = cur.count + 1
		}
		if h.studyStall.CompareAndSwap(cur, next) {
			return next.count
		}
	}
}

func (b *XwalBackend) MarkStudySealed(ariaID string, lt uint64) {
	h, err := b.handle(ariaID)
	if err != nil {
		return
	}
	for {
		cur := h.studySealed.Load()
		if lt <= cur || h.studySealed.CompareAndSwap(cur, lt) {
			return
		}
	}
}

func (b *XwalBackend) openRowLog(ariaID, key, ch string) (arialog.Log[[]json.RawMessage], error) {
	h, err := b.handle(ariaID)
	if err != nil {
		return nil, err
	}

	b.mu.Lock()
	if c := h.trans[key]; c != nil {
		b.mu.Unlock()
		return c, nil
	}
	cache := b.rowCacheFor(key, ch)
	b.mu.Unlock()
	if err := b.refuseUnreadableChannel(ariaID, ch); err != nil {
		return nil, err
	}
	inner := newXwalLog[[]json.RawMessage](b.store, ariaID, ch, false)
	inner.strict = ch == chanUI
	c := newTreeLog[[]json.RawMessage](
		inner,
		ariaID, cache, transEntrySize, transKey[[]json.RawMessage],
		func() []fwtree.Ref { return b.store.Lineage(ariaID) }).
		// A coordinate holds exactly one entry (the channel is addressed by its
		// own LT), so the writer's append can be published rather than fetched back.
		seedingTail().
		withNodeOpener(func(node string) arialog.Log[[]json.RawMessage] {
			return newXwalLog[[]json.RawMessage](b.store, node, ch, false)
		})
	b.mu.Lock()
	if existing := h.trans[key]; existing != nil {
		b.mu.Unlock()
		return existing, nil
	}
	h.trans[key] = c
	b.mu.Unlock()
	return c, nil
}

func (b *XwalBackend) FormState(ariaID string) (form.Snapshot, error) {
	at, err := b.FormAt(ariaID)
	return at.Snapshot, err
}

// FormAt answers both from one atomic load; asking twice can pair a state
// from before a write with a version from after it.
func (b *XwalBackend) FormAt(ariaID string) (FormAt, error) {
	f, err := b.visibleForm(ariaID)
	if err != nil {
		return FormAt{}, err
	}
	return f.Read(), nil
}

func (b *XwalBackend) FormSince(ariaID string, since uint64) (FormSince, error) {
	f, err := b.visibleForm(ariaID)
	if err != nil {
		return FormSince{}, err
	}
	return f.Since(since), nil
}

func (b *XwalBackend) visibleForm(ariaID string) (*Form, error) {
	f, err := b.form(ariaID)
	if err != nil {
		return nil, err
	}
	if b.IsHusk(ariaID) {
		return nil, fmt.Errorf("form %s: %w", ariaID, xwal.ErrUnknownTrunk)
	}
	return f, nil
}

func (b *XwalBackend) IsHusk(id string) bool {
	if b.buriedState.Load() == buriedNone || !b.Buried(id) {
		return false
	}
	meta, err := b.Meta(id)
	return err == nil && meta != nil && meta.Husk && meta.TombstonedAtMS > 0
}

func (b *XwalBackend) form(ariaID string) (*Form, error) {
	if _, ok := legacyLibrettoSource(ariaID); ok {
		return nil, fmt.Errorf("form %s: a libretto left by an older store is not a form", ariaID)
	}
	if isReservedForm(ariaID) {
		return b.reservedForm(ariaID)
	}
	if b.closed.Load() {
		return nil, ErrClosed
	}
	b.mu.Lock()
	b.seenLocked(ariaID)
	if f := b.forms[ariaID]; f != nil {
		b.mu.Unlock()
		return f, nil
	}
	b.mu.Unlock()

	// Replay outside the registry lock: it reads files, and holding the map
	// through that would serialize every aria behind one cold open.
	if err := b.refuseUnreadableChannel(ariaID, chanForm); err != nil {
		return nil, err
	}
	opened, err := OpenForm(&xwalFormLog{backend: b, ariaID: ariaID})
	if err != nil {
		return nil, err
	}
	return b.registerForm(ariaID, opened)
}

func (b *XwalBackend) registerForm(ariaID string, opened *Form) (*Form, error) {
	// Registered where the form is opened, so every writer passes it.
	opened.OnCommit(func(c Commit) { b.formCommitted(ariaID, c.Patch, opened) })

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		opened.Close()
		return nil, ErrClosed
	}
	if existing := b.forms[ariaID]; existing != nil {
		opened.Close() // lost the race; the winner owns the channel
		return existing, nil
	}
	b.forms[ariaID] = opened
	return opened, nil
}

func (b *XwalBackend) residentForm(parent string) *formState {
	if parent == "" {
		return nil
	}
	b.mu.Lock()
	pf := b.forms[parent]
	b.mu.Unlock()
	if pf == nil {
		return nil
	}
	st, _ := pf.inheritedAt()
	return st
}

func (b *XwalBackend) openForkedForm(child, parent string, st *formState, inherited uint64) {
	if st == nil || st.version > inherited {
		return
	}
	if info, ok := b.store.trunks.InfoLight(child); !ok || info.Parent != parent {
		return
	}
	if err := b.refuseUnreadableChannel(child, chanForm); err != nil {
		return
	}
	opened, err := openFormFrom(&xwalFormLog{backend: b, ariaID: child}, st, st.version+1)
	if err != nil {
		return
	}
	if _, err := b.registerForm(child, opened); err != nil {
		slog.Debug("fork: warm form not registered", "child", child, "err", err)
	}
}

func (b *XwalBackend) formCommitted(ariaID string, patch message.Patch, f *Form) {
	b.wroteTo(ariaID, time.Now().UnixMilli())
	b.roleCommitted(ariaID, patch, f.Read().Snapshot)
	b.identityCommitted(ariaID, patch, f)
	if namesOutfit(patch) {
		b.labelChanged(ariaID)
		b.mirrorFormLifetime(ariaID, f.Read().Snapshot)
		return
	}
	b.ttlCommitted(ariaID, patch)
}

func (b *XwalBackend) stampCommitted(ariaID string, stamped message.Patch) {
	if stamped.IsIdentity() {
		return
	}
	f, err := b.form(ariaID)
	if err != nil {
		slog.Warn("birth: stamp not mirrored", "aria", ariaID, "err", err)
		return
	}
	b.formCommitted(ariaID, stamped, f)
}

func namesOutfit(patch message.Patch) bool {
	for _, k := range []string{keyOutfitName, keyOutfitVer, keyLegacyName, keyLegacyVer} {
		if _, ok := patch.Entry(k); ok {
			return true
		}
	}
	return false
}

// WatchForm opens the Form if nobody had, so a listener can follow a dormant
// aria without an agent.
func (b *XwalBackend) WatchForm(ariaID string, fn func(Commit)) error {
	b.touch(ariaID)
	f, err := b.form(ariaID)
	if err != nil {
		return err
	}
	f.OnCommit(fn)
	return nil
}

func (b *XwalBackend) FormVersion(ariaID string) (uint64, error) {
	f, err := b.visibleForm(ariaID)
	if err != nil {
		return 0, err
	}
	return f.Read().Version, nil
}

func (b *XwalBackend) FormStateAt(ariaID string, version uint64) (form.Snapshot, error) {
	f, err := b.visibleForm(ariaID)
	if err != nil {
		return form.Snapshot{}, err
	}
	return f.StateAt(version)
}

// FormPatchesBetween is a read-only view on the form's published patch array;
// the caller must not retain or mutate it.
func (b *XwalBackend) FormPatchesBetween(ariaID string, after, upTo uint64) ([]VersionedPatch, error) {
	f, err := b.visibleForm(ariaID)
	if err != nil {
		return nil, err
	}
	return f.PatchesBetween(after, upTo)
}

// ApplyForm returns the patch's durable index in the form channel: the append
// position, not an IR LT, since several patches can arrive between two turns.
func (b *XwalBackend) ApplyForm(ariaID string, patch message.Patch) (uint64, error) {
	b.touch(ariaID)
	v, err := b.ApplyFormWrite(ariaID, FormWrite{Patch: patch})
	return v.Version, err
}

func (b *XwalBackend) conversationBound(id string) bool {
	kind, ok := b.store.trunks.Kind(id)
	return ok && kind == string(kindConversation)
}

func (b *XwalBackend) FormReclaimable(ariaID string) (bool, error) {
	f, err := b.form(ariaID)
	if err != nil {
		return false, err
	}
	return f.Reclaimable(), nil
}

func (b *XwalBackend) ApplyFormPrivileged(ariaID string, patch message.Patch) (uint64, error) {
	v, _, err := b.ApplyFormEffectPrivilegedIf(ariaID, patch, 0)
	return v, err
}

// ApplyFormEffectPrivilegedIf: without the guard, two writers of
// system.studies silently overwrite each other.
func (b *XwalBackend) ApplyFormEffectPrivilegedIf(ariaID string, patch message.Patch,
	ifVersion uint64) (uint64, message.Patch, error) {
	f, err := b.form(ariaID)
	if err != nil {
		return 0, message.Patch{}, err
	}
	v, applied, err := f.ApplyEffectPrivileged(patch, ifVersion)
	if errors.Is(err, ErrFormSealed) && ifVersion == 0 {
		if mirrored, ok, merr := b.applySealedLifetimeWrite(ariaID, v, FormWrite{Patch: patch}, true); ok {
			return mirrored.Version, mirrored.Applied, merr
		}
	}
	return v, applied, err
}

func (b *XwalBackend) SubmitFormPrivileged(ariaID string, patch message.Patch) (func() (uint64, error), error) {
	f, err := b.form(ariaID)
	if err != nil {
		return nil, err
	}
	t, err := f.submit(&formWrite{patch: patch, intent: Ensure, priv: true})
	if err != nil {
		return nil, err
	}
	return func() (uint64, error) {
		v, _, err := f.Await(context.Background(), t)
		if errors.Is(err, ErrFormSealed) {
			if mirrored, ok, merr := b.applySealedLifetimeWrite(ariaID, v, FormWrite{Patch: patch}, true); ok {
				return mirrored.Version, merr
			}
		}
		return v, err
	}, nil
}

func (b *XwalBackend) ApplyFormWrite(ariaID string, w FormWrite) (FormVerdict, error) {
	if touchesRetention(w.Patch) && b.conversationBound(ariaID) {
		return FormVerdict{}, ErrRetentionOnConversation
	}
	f, err := b.form(ariaID)
	if err != nil {
		return FormVerdict{}, err
	}
	if w.Origin.Aria != "" && w.Origin.Roles == nil {
		w.Origin.Roles = b.RolesHeldBy(w.Origin.Aria)
	}
	v, err := f.ApplyWrite(w)
	if errors.Is(err, ErrFormSealed) {
		if mirrored, ok, merr := b.applySealedLifetimeWrite(ariaID, v.Version, w, false); ok {
			return mirrored, merr
		}
	}
	return v, err
}

func (b *XwalBackend) applySealedLifetimeWrite(ariaID string, version uint64, w FormWrite, priv bool) (FormVerdict, bool, error) {
	if b.Buried(ariaID) || !isLifetimeOnlyPatch(w.Patch) {
		return FormVerdict{}, false, nil
	}
	n, ok := b.store.Node(ariaID)
	if !ok || (n.Kind != KindConversation && n.Kind != KindForm) {
		return FormVerdict{}, false, nil
	}
	if w.Origin.Seq != 0 && (w.Intent == Assert || w.IfVersion != 0) {
		return FormVerdict{Version: version}, true, ErrSeqConditional
	}
	if w.IfVersion != 0 && version != w.IfVersion {
		return FormVerdict{Version: version}, true, fmt.Errorf("%w: at version %d, not %d: re-read and retry",
			ErrFormMoved, version, w.IfVersion)
	}
	if err := form.CheckWritable(w.Patch, priv); err != nil {
		return FormVerdict{Version: version}, true, err
	}
	b.ttlCommitted(ariaID, w.Patch)
	return FormVerdict{Version: version, Applied: w.Patch}, true, nil
}

func isLifetimeOnlyPatch(patch message.Patch) bool {
	ents := patch.Entries()
	if len(ents) == 0 {
		return false
	}
	for _, ent := range ents {
		if !isLifetimeKey(ent.Key) {
			return false
		}
	}
	return true
}

func isLifetimeKey(key string) bool {
	switch key {
	case SystemTTLKey, SystemTTLMaxKey, SystemKeepaliveKey, SystemRetiredKey, RetiredKey, SystemReapIfEmptyKey,
		ReapedKey, ReapedUntilKey, ReapedByKey, "system.reaped", "system.reaped_until", "system.reaped_by":
		return true
	}
	return false
}

func (b *XwalBackend) FormLastSeq(ariaID, principal, client string) (uint64, error) {
	f, err := b.form(ariaID)
	if err != nil {
		return 0, err
	}
	return f.LastSeq(principal, client), nil
}

// ForkWith is the one birth verb: `fig new` spawns under the null root, `fig fork`
// forks an aria, and the patch is the child's identity.
func (b *XwalBackend) ForkWith(parent string, atMainLT uint64, patch message.Patch, opts ...BirthOption) (string, uint64, error) {
	defer b.bears(parent)()
	// Every path that gives a bound form a copy is a refcount participant; this is
	// the one a live `fig fork` takes.
	if pm, _ := b.Meta(parent); pm != nil && pm.RetiredAtMS > 0 {
		patch = form.Merge(patch, form.Build(form.Snapshot{}, nil, form.RuntimeDrops(RetiredKey)))
	}
	inherited, err := b.inheritedBoard(parent)
	if err != nil {
		return "", 0, err
	}
	if err := b.refuseBirthUnderASeal(parent, inherited); err != nil {
		return "", 0, err
	}
	if inherited.Has(SystemSuccessionFailedKey) {
		patch = form.Merge(patch, form.Build(form.Snapshot{}, nil, []string{SystemSuccessionFailedKey}))
	}
	for _, k := range append(form.RuntimeDrops(form.FailureKeys...), form.SandboxBoundKey, form.SandboxUnreapedKey) {
		if inherited.Has(k) {
			patch = form.Merge(patch, form.Build(form.Snapshot{}, nil, []string{k}))
		}
	}
	if err := form.CheckKind(inherited, inherited.Apply(patch), true); err != nil {
		return "", 0, err
	}
	if pm, _ := b.Meta(parent); pm != nil && pm.ReapedAtMS > 0 {
		patch = form.Merge(patch, form.Build(form.Snapshot{}, nil, form.RuntimeDrops(ReapedKey, ReapedUntilKey, ReapedByKey)))
	}
	patch = b.withWhatTheCutHolds(parent, atMainLT, patch)
	warm := b.residentForm(parent)
	if parent != "" && !b.store.isStump(parent) {
		lift, err := b.authorityAtFork(parent, atMainLT, warm)
		if err != nil {
			return "", 0, err
		}
		if write := b.writtenAtBirth(parent, lift, births(opts).bound); write != nil {
			opts = append(opts, write)
		}
	}
	child, version, stamped, err := b.store.ForkWith(parent, atMainLT, patch, opts...)
	if err != nil {
		return "", 0, err
	}
	defer mark.Span("fork.part", "part", "after")()
	b.mirrorMintedBy(child, births(opts))
	// The Form for a node born a moment ago must not be a replay of a channel
	// that was empty when someone opened it first. Close what is dropped: a
	// Form holds a writer.
	b.dropForm(child)
	own := uint64(1)
	if !stamped.IsIdentity() {
		own++
	}
	if atMainLT == 0 && version >= own {
		b.openForkedForm(child, parent, warm, version-own)
	}
	b.inheritStudies(parent, child)
	b.stampCommitted(child, stamped)
	b.lifetimeAtBirth(child)
	b.recordForkTurn(child)
	b.born(child)
	return child, version, nil
}

func (b *XwalBackend) inheritedBoard(parent string) (form.Snapshot, error) {
	if _, held := b.NodeLink(parent); parent == "" || !held {
		return form.Snapshot{}, nil
	}
	snap, err := b.FormState(parent)
	if err != nil && b.Buried(parent) {
		return form.Snapshot{}, fmt.Errorf("fork: %s %w", parent, ErrBeingDeleted)
	}
	if err != nil {
		return form.Snapshot{}, fmt.Errorf("%w: %w", ErrParentUnreadable, err)
	}
	return snap, nil
}

// recordForkTurn records the turn a new fork's base falls in, read from the
// parent now while its log is warm. Best effort: a fork without one is
// answered the old way by whoever next needs it, and that reader records what
// it computed.
func (b *XwalBackend) recordForkTurn(child string) {
	me, ok := b.store.trunks.InfoLight(child)
	if !ok || me.Kind != string(kindConversation) || me.Parent == "" || me.BranchedLT == 0 {
		return
	}
	parent, ok := b.store.trunks.InfoLight(me.Parent)
	if !ok || parent.Kind != string(kindConversation) {
		return
	}
	turn, exact := TurnAtLT(b.OpenNode(me.Parent), me.BranchedLT)
	if err := b.RecordBaseTurn(child, me.BranchedLT, turn, exact); err != nil {
		slog.Debug("fork: base turn not recorded", "child", child, "err", err)
	}
}

// RecordBaseTurn persists the turn a trunk's fork base falls in, in its
// parent's turn space.
func (b *XwalBackend) RecordBaseTurn(trunk string, baseLT, turn uint64, exact bool) error {
	return b.store.trunks.SetBranchedTurn(trunk, baseLT, turn, exact)
}

// CreateForm: `fig form new` spawns under the null root, `fig form fork` duplicates
// a form. Same form-cache hygiene as ForkWith.
func (b *XwalBackend) CreateForm(parent string, patch message.Patch, opts ...BirthOption) (string, uint64, error) {
	inherited, err := b.inheritedBoard(parent)
	if err != nil {
		return "", 0, err
	}
	if err := b.refuseBirthUnderASeal(parent, inherited); err != nil {
		return "", 0, err
	}
	patch = models.RecordRoute(inherited, patch)
	if err := form.CheckKind(inherited, inherited.Apply(patch), true); err != nil {
		return "", 0, err
	}
	if parent != "" && !b.store.isStump(parent) {
		lift, err := b.authorityAtFork(parent, 0, b.residentForm(parent))
		if err != nil {
			return "", 0, err
		}
		if write := b.writtenAtBirth(parent, lift, births(opts).bound); write != nil {
			opts = append(opts, write)
		}
	}
	id, version, stamped, err := b.store.CreateForm(parent, patch, opts...)
	if err != nil {
		return "", 0, err
	}
	bt := births(opts)
	b.mirrorMintedBy(id, bt)
	b.dropForm(id)
	b.stampCommitted(id, stamped)
	if !bt.template {
		b.lifetimeAtBirth(id)
	}
	if parent != "" {
		b.roleFromState(id)
	} else {
		b.roleCommitted(id, patch, form.Snapshot{}.Apply(patch))
	}
	b.born(id)
	return id, version, nil
}

func (b *XwalBackend) CreateOutfit(name string, patch message.Patch) (string, error) {
	id, err := b.store.CreateOutfit(name, patch)
	if err == nil {
		b.born(id)
	}
	return id, err
}

func (b *XwalBackend) CreateConversation(outfitID string, opts ...BirthOption) (string, error) {
	id, err := b.store.CreateConversation(outfitID)
	if err != nil {
		return "", err
	}
	b.mirrorMintedBy(id, births(opts))
	b.lifetimeAtBirth(id)
	b.born(id)
	return id, nil
}
func (b *XwalBackend) Fork(ariaID string) (cont, alt string, err error) {
	defer b.bears(ariaID)()
	inherited, _ := b.FormState(ariaID)
	if err := b.refuseBirthUnderASeal(ariaID, inherited); err != nil {
		return "", "", err
	}
	cont, alt, err = b.store.Fork(ariaID)
	if err == nil {
		b.born(cont)
		b.born(alt)
		b.inheritStudies(ariaID, alt)
	}
	return cont, alt, err
}
func (b *XwalBackend) ForkAt(ariaID string, atMainLT uint64) (cont, alt string, err error) {
	defer b.bears(ariaID)()
	inherited, _ := b.FormState(ariaID)
	if err := b.refuseBirthUnderASeal(ariaID, inherited); err != nil {
		return "", "", err
	}
	cont, alt, err = b.store.ForkAt(ariaID, atMainLT)
	if err == nil {
		b.born(cont)
		b.born(alt)
		b.inheritStudies(ariaID, alt)
	}
	return cont, alt, err
}

func (b *XwalBackend) OwnerResolution(ariaID string, atMainLT uint64) (OwnerInfo, error) {
	o, err := b.store.OwnerOf(ariaID, atMainLT)
	if err != nil {
		return OwnerInfo{}, err
	}
	return OwnerInfo{Trunk: o.Trunk, Outfit: o.Stump, IsRoot: o.IsRoot}, nil
}

// A node's outfit is resolved here: the store knows ids and topology, the
// backend knows how to read a node.
func (b *XwalBackend) Node(id string) (NodeView, bool) {
	if isReservedForm(id) {
		return NodeView{ID: id, Kind: string(kindForm), Stump: id}, true
	}
	n, ok := b.store.Node(id)
	if ok {
		b.label(&n)
	}
	return n, ok
}

func (b *XwalBackend) NodeLink(id string) (NodeLink, bool) { return b.store.NodeLink(id) }

func (b *XwalBackend) Nodes() []NodeView { return b.labelAll(b.unburied(b.store.Nodes())) }
func (b *XwalBackend) NodeID() string    { return b.store.NodeID() }
func (b *XwalBackend) MatchID(prefix string, limit int) []string {
	if b.buriedState.Load() == buriedNone {
		return b.store.MatchID(prefix, limit)
	}
	ids := slices.DeleteFunc(b.store.MatchID(prefix, -1), b.Buried)
	if limit >= 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	return ids
}
func (b *XwalBackend) Conversations() []NodeView {
	return b.labelAll(b.unburied(b.store.Conversations()))
}
func (b *XwalBackend) Forms() []NodeView {
	return b.unburied(b.store.Forms())
}

func (b *XwalBackend) UnreapedConversations() []NodeView {
	all := b.store.topologySnapshot().conversations
	b.ttlMu.Lock()
	b.seedLifetimesLocked()
	var nodes []NodeView
	for _, n := range all {
		if _, reaped := b.reaped[n.ID]; !reaped && !b.buried[n.ID] {
			nodes = append(nodes, n)
		}
	}
	b.ttlMu.Unlock()
	return b.labelAll(nodes)
}

func (b *XwalBackend) IsReaped(id string) bool {
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	b.seedLifetimesLocked()
	_, reaped := b.reaped[id]
	return reaped
}
func (b *XwalBackend) ConversationIDs() []string {
	ids := b.store.ConversationIDs()
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	b.seedLifetimesLocked()
	if len(b.buried) == 0 {
		return ids
	}
	return slices.DeleteFunc(ids, func(id string) bool { return b.buried[id] })
}

func (b *XwalBackend) unburied(nodes []NodeView) []NodeView {
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	b.seedLifetimesLocked()
	if len(b.buried) == 0 {
		return nodes
	}
	return slices.DeleteFunc(nodes, func(n NodeView) bool { return b.buried[n.ID] })
}

func (b *XwalBackend) Buried(id string) bool {
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	b.seedLifetimesLocked()
	return b.buried[id]
}

const (
	buriedUnknown int32 = iota
	buriedNone
	buriedSome
)

func (b *XwalBackend) Vanished(id string) (bool, error) {
	if b.Buried(id) {
		return true, nil
	}
	return b.store.trunks.Vanished(id)
}

func (b *XwalBackend) unlinked(ids []string) {
	for _, id := range ids {
		if err := os.Remove(b.metaPath(id)); err != nil && !os.IsNotExist(err) {
			slog.Warn("tombstone: meta marker not removed", "aria", id, "err", err)
		}
		b.mu.Lock()
		delete(b.metas, id)
		b.mu.Unlock()
		b.forgetPresent(id)
	}
}

type outfitLabel struct{ name, version string }

// labelAll resolves each distinct stump once; per-node locking cost more than
// the read it protected.
func (b *XwalBackend) labelAll(nodes []NodeView) []NodeView {
	// Two shapes: an aria under a stump takes the stump's label, an aria born
	// of ForkWith states its own on its form.
	var stumps []string
	stumpAt := map[string]int{}
	var own []int
	slot := make([]int, len(nodes))
	for i := range nodes {
		stump := nodes[i].Stump
		if stump == "" {
			slot[i] = -1 - len(own)
			own = append(own, i)
			continue
		}
		at, ok := stumpAt[stump]
		if !ok {
			at = len(stumps)
			stumpAt[stump] = at
			stumps = append(stumps, stump)
		}
		slot[i] = at
	}
	labels := make([]outfitLabel, len(stumps)+len(own))
	eachInParallel(len(labels), func(k int) {
		if k < len(stumps) {
			labels[k] = b.stumpLabel(stumps[k])
			return
		}
		labels[k] = b.labelOf(&nodes[own[k-len(stumps)]])
	})
	for i := range nodes {
		k := slot[i]
		if k < 0 {
			k = len(stumps) - 1 - k
		}
		nodes[i].Outfit, nodes[i].Version = labels[k].name, labels[k].version
	}
	return nodes
}

func (b *XwalBackend) label(n *NodeView) {
	l := b.labelOf(n)
	n.Outfit, n.Version = l.name, l.version
}

func (b *XwalBackend) labelOf(n *NodeView) outfitLabel {
	if n.Stump != "" {
		return b.stumpLabel(n.Stump)
	}
	b.mu.Lock()
	l, ok := b.labels[n.ID]
	b.mu.Unlock()
	if ok {
		return l
	}
	snap, err := b.FormState(n.ID)
	if err != nil {
		return outfitLabel{}
	}
	l = outfitLabel{name: snapString(snap, keyOutfitName), version: snapString(snap, keyOutfitVer)}
	if l.name == "" {
		l.name, l.version = snapString(snap, keyLegacyName), snapString(snap, keyLegacyVer)
	}
	b.mu.Lock()
	if b.labels == nil {
		b.labels = map[string]outfitLabel{}
	}
	b.labels[n.ID] = l
	b.mu.Unlock()
	return l
}

// labelChanged is the whole invalidation: every write to a form passes
// through this backend.
func (b *XwalBackend) labelChanged(ariaID string) {
	b.mu.Lock()
	delete(b.labels, ariaID)
	b.mu.Unlock()
}

// stumpLabel reads the birth patch, the only authoritative statement of name
// and version (a form key of the same name is the agent's mutable copy).
// Memoized for the process: id -> label is a pure function.
func (b *XwalBackend) stumpLabel(id string) outfitLabel {
	b.mu.Lock()
	l, ok := b.labels[id]
	b.mu.Unlock()
	if ok {
		return l
	}
	if snap, err := b.FormState(id); err == nil {
		l = outfitLabel{name: snapString(snap, keyOutfitName), version: snapString(snap, keyOutfitVer)}
		if l.name == "" {
			l.name, l.version = snapString(snap, keyLegacyName), snapString(snap, keyLegacyVer)
		}
		// Only a successful read is memoized: the licence is that content cannot
		// change, which says nothing about an error.
		b.mu.Lock()
		if b.labels == nil {
			b.labels = map[string]outfitLabel{}
		}
		b.labels[id] = l
		b.mu.Unlock()
	}
	return l
}

func snapString(s form.Snapshot, key string) string {
	raw, ok := s.Get(key)
	if !ok {
		return ""
	}
	var out string
	if json.Unmarshal(raw, &out) != nil {
		return ""
	}
	return out
}

func (b *XwalBackend) touch(id string) {
	b.mu.Lock()
	b.touchLocked(id)
	b.mu.Unlock()
}

// dropForm forgets and closes: a delete that only forgets leaves the writer behind.
func (b *XwalBackend) dropForm(id string) {
	b.mu.Lock()
	f := b.forms[id]
	delete(b.forms, id)
	b.mu.Unlock()
	if f != nil {
		f.Close()
	}
}

func (b *XwalBackend) dropOpenedBriefly(id string) {
	if b.stepsRun {
		b.dropFormAtRest(id)
		return
	}
	b.dropForm(id)
}

func (b *XwalBackend) dropFormAtRest(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if f := b.forms[id]; f != nil && f.CloseAtRest() {
		delete(b.forms, id)
	}
}

// Touch is use, not sight: a listing reads a form per row, and refreshing the
// idle clock there kept every aria resident as long as anyone ran `fig ls`.
// Opening a form only records the aria; reading its history, writing its form
// or subscribing refreshes the clock.
func (b *XwalBackend) seenLocked(id string) {
	if b.touched != nil {
		if _, ok := b.touched[id]; !ok {
			b.touched[id] = time.Now()
		}
	}
}

func (b *XwalBackend) touchLocked(id string) {
	if b.touched != nil {
		b.touched[id] = time.Now()
	}
}

// Eviction walks held, not the touch map alone: an aria whose touch entry
// was dropped would otherwise keep its caches forever.
func (b *XwalBackend) held() map[string]struct{} {
	ids := make(map[string]struct{}, len(b.touched))
	for id := range b.touched {
		ids[id] = struct{}{}
	}
	for id := range b.open {
		ids[id] = struct{}{}
	}
	for id := range b.forms {
		ids[id] = struct{}{}
	}
	for id := range b.metas {
		ids[id] = struct{}{}
	}
	return ids
}

func (b *XwalBackend) SetIRWindow(n int) {
	b.mu.Lock()
	b.irWindow = n
	b.mu.Unlock()
}

// SetTranslationBudget bounds the decoded translations of every aria
// together: one tree, one budget.
func (b *XwalBackend) SetTranslationBudget(n int) {
	b.mu.Lock()
	b.transBudget = n
	b.mu.Unlock()
	b.transTree.SetLimit(int64(n))
}

// SetIRBudget: the same, for the IR tree.
func (b *XwalBackend) SetIRBudget(n int) {
	b.mu.Lock()
	b.irBudget = n
	b.mu.Unlock()
	b.irTree.SetLimit(int64(n))
}

// TrimResident: the caller decides when, this decides how.
func (b *XwalBackend) TrimResident(live map[string]bool, keep int) int {
	b.mu.Lock()
	handles := make([]*ariaHandle, 0, len(b.open))
	for id, h := range b.open {
		if !live[id] {
			handles = append(handles, h)
		}
	}
	b.mu.Unlock()

	released := 0
	for _, h := range handles {
		if h.ir != nil {
			released += h.ir.Trim(keep)
		}
	}
	return released
}

// ResidentRows is the number a window bounds, as opposed to Resident's aria count.
func (b *XwalBackend) ResidentRows() int {
	n, _ := b.residency()
	return n
}

// ResidentFormPatches is the number form_patch_window bounds.
func (b *XwalBackend) ResidentFormPatches() int {
	b.mu.Lock()
	forms := make([]*Form, 0, len(b.forms))
	for _, f := range b.forms {
		forms = append(forms, f)
	}
	b.mu.Unlock()
	n := 0
	for _, f := range forms {
		n += len(f.state.Load().patches)
	}
	return n
}

// ResidentIRBytes is the number to watch: rows are a poor proxy, the large
// entries cluster at the tail.
func (b *XwalBackend) ResidentIRBytes() int {
	_, n := b.residency()
	return n
}

func (b *XwalBackend) residency() (rows, bytes int) {
	rows, bytes, _, _ = b.residencyAll()
	return rows, bytes
}

func (b *XwalBackend) residencyAll() (irRows, irBytes, trRows, trBytes int) {
	b.mu.Lock()
	handles := make([]*ariaHandle, 0, len(b.open))
	for _, h := range b.open {
		handles = append(handles, h)
	}
	b.mu.Unlock()

	for _, h := range handles {
		if h.ir != nil {
			irRows += h.ir.Resident()
			irBytes += h.ir.ResidentBytes()
		}
		for _, t := range h.trans {
			if t == nil {
				continue
			}
			trRows += t.Resident()
			trBytes += t.ResidentBytes()
		}
	}
	return irRows, irBytes, trRows, trBytes
}

func (b *XwalBackend) ResidentTranslationRows() int {
	_, _, rows, _ := b.residencyAll()
	return rows
}

func (b *XwalBackend) ResidentTranslationBytes() int {
	_, _, _, bytes := b.residencyAll()
	return bytes
}

func (b *XwalBackend) EvictIdle(live map[string]bool, idle time.Duration) int {
	cutoff := time.Now().Add(-idle)
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for id := range b.held() {
		if live[id] {
			continue
		}
		if at, ok := b.touched[id]; ok && at.After(cutoff) {
			continue
		}
		// A form somebody is streaming from is not idle: evicting it orphans the
		// subscriber, since the next write builds a new Form the old instance
		// never hears from.
		if f := b.forms[id]; f != nil && f.Subscribed() {
			continue
		}
		if _, held := b.open[id]; !held {
			if _, hasForm := b.forms[id]; !hasForm {
				if _, hasMeta := b.metas[id]; !hasMeta {
					delete(b.touched, id)
					continue
				}
			}
		}
		if f := b.forms[id]; f != nil && !f.CloseAtRest() {
			continue
		}
		delete(b.open, id)
		delete(b.forms, id)
		delete(b.metas, id)
		delete(b.touched, id)
		n++
	}
	return n
}

func (b *XwalBackend) Resident() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.open)
}

// dropHandle: no xwal to close, handles own none.
func (b *XwalBackend) dropHandle(id string) {
	b.mu.Lock()
	delete(b.open, id)
	b.mu.Unlock()
}

func (b *XwalBackend) metaPath(id string) string {
	return metaSidecar(b.root, id)
}

func readJSON[T any](path string) (*T, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	body, _ := json.MarshalIndent(v, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (b *XwalBackend) Meta(ariaID string) (*AriaMeta, error) {
	c := b.metaCache(ariaID)
	st, err := c.loadOnce(b.metaPath(ariaID))
	if err != nil {
		return nil, err
	}
	if st.Value == nil {
		return nil, nil
	}
	value := *st.Value
	if value.MetaVersion < CurrentMetaVersion {
		if up := b.healIdentity(ariaID, st, &value); up != nil {
			return up, nil
		}
	}
	return &value, nil
}

// UpdateMeta: the record has two writers (the agent's counts, a bound form commit
// mirroring system.ttl), and a whole-record SetMeta from either dropped what
// the other wrote.
func (b *XwalBackend) UpdateMeta(ariaID string, mutate func(*AriaMeta)) error {
	c := b.metaCache(ariaID)
	c.mu.Lock()
	defer c.mu.Unlock()
	st, err := c.loadOnce(b.metaPath(ariaID))
	if err != nil {
		return err
	}
	meta := &AriaMeta{}
	if st.Value != nil {
		value := *st.Value
		meta = &value
	}
	mutate(meta)
	return b.writeMetaLocked(ariaID, c, meta)
}

func (b *XwalBackend) SeedMeta(ariaID string, seed func(own AriaMeta) AriaMeta) error {
	if err := b.UpdateMeta(ariaID, func(m *AriaMeta) { *m = seed(*m) }); err != nil {
		return err
	}
	b.noteLifetime(ariaID)
	return nil
}

func (b *XwalBackend) mirrorMintedBy(id string, bt birthSpec) {
	if bt.mintedBy == "" {
		return
	}
	c := b.metaCache(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	meta := &AriaMeta{}
	st, err := c.loadOnce(b.metaPath(id))
	if err == nil && st.Value != nil {
		value := *st.Value
		meta = &value
	}
	meta.MintedBy, meta.MintedAtRoot = bt.mintedBy, bt.atRoot
	if err := b.writeMetaRawLocked(id, c, meta); err != nil {
		slog.Error("birth: minted_by not mirrored into meta", "id", id, "err", err)
	}
}

func (b *XwalBackend) writeMetaLocked(ariaID string, c *metaCache, meta *AriaMeta) error {
	if meta != nil {
		meta.MintedBy, meta.MintedAtRoot = "", false
		if prev, err := c.loadOnce(b.metaPath(ariaID)); err == nil && prev.Value != nil {
			meta.MintedBy, meta.MintedAtRoot = prev.Value.MintedBy, prev.Value.MintedAtRoot
		}
	}
	return b.writeMetaRawLocked(ariaID, c, meta)
}

func (b *XwalBackend) writeMetaRawLocked(ariaID string, c *metaCache, meta *AriaMeta) error {
	if b.closed.Load() {
		return ErrClosed
	}
	if meta != nil {
		meta.MetaVersion = CurrentMetaVersion
	}
	if err := writeJSON(b.metaPath(ariaID), meta); err != nil {
		return err
	}
	st := &metaState{}
	if meta != nil {
		value := *meta
		st.Value = &value
	}
	c.state.Store(st)
	b.store.changes.mark(ariaID)
	return nil
}

func (b *XwalBackend) SetMeta(ariaID string, meta *AriaMeta) error {
	c := b.metaCache(ariaID)
	c.mu.Lock()
	err := b.writeMetaLocked(ariaID, c, meta)
	c.mu.Unlock()
	if err == nil {
		b.ttlNoted(ariaID, meta)
	}
	return err
}

// metaCache does not touch: a listing reads every sidecar, and touching there
// kept everything resident as long as anyone ran `fig ls`.
func (b *XwalBackend) metaCache(ariaID string) *metaCache {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.metas[ariaID]
	if c == nil {
		c = &metaCache{}
		b.metas[ariaID] = c
	}
	return c
}

func (b *XwalBackend) DeleteSet(ariaID string) []string {
	return slices.DeleteFunc(b.store.DeleteSet(ariaID), func(id string) bool { return id != ariaID && b.Buried(id) })
}

// bury tombstones each doomed form, then forgets the aria's caches, for every
// id in the set: a recursive delete must not leave children's forms resident,
// pointed at files that no longer exist.
func (b *XwalBackend) bury(doomed []string) { b.buryAs("deleted", doomed, false) }

func (b *XwalBackend) buryAsHusk(id string) {
	b.store.trunks.BarUntilUnlinked([]string{id})
	b.uncast(id)
	b.buryAs("deleted", []string{id}, true)
}

func (b *XwalBackend) uncast(id string) {
	snap, err := b.FormState(id)
	if err != nil {
		return
	}
	if v := snap.Lookup(targetAriaKey); v == nil || *v == "" {
		return
	}
	if _, err := b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, nil, []string{targetAriaKey})); err != nil {
		slog.Warn("husk: the role was not uncast", "form", id, "err", err)
	}
}

func (b *XwalBackend) buryAs(reason string, doomed []string, husk bool) {
	for _, id := range doomed {
		b.releaseStudies(id)
		if f, err := b.form(id); err != nil {
			slog.Warn("tombstone: form unreadable", "aria", id, "err", err)
		} else if _, err := f.Tombstone(reason); err != nil {
			slog.Warn("tombstone: not recorded", "aria", id, "err", err)
		} else if !f.Reclaimable() {
			slog.Info("tombstone: unlinking a form still being read", "aria", id)
		}
		b.dropHandle(id)
		b.forgetReadable(id)
		if husk {
			b.dropFormAtRest(id)
		} else {
			b.dropForm(id)
		}
		b.mu.Lock()
		delete(b.metas, id)
		delete(b.lastTS, id)
		delete(b.labels, id)
		b.mu.Unlock()
		b.ttlMu.Lock()
		delete(b.access, id)
		delete(b.ttl, id)
		b.seedLifetimesLocked()
		if b.buried == nil {
			b.buried = map[string]bool{}
		}
		b.buried[id] = true
		b.buriedState.Store(buriedSome)
		b.ttlMu.Unlock()
		if err := writeJSON(b.metaPath(id), &AriaMeta{TombstonedAtMS: time.Now().UnixMilli(), Husk: husk, MetaVersion: CurrentMetaVersion}); err != nil {
			slog.Warn("tombstone: meta marker not written", "aria", id, "err", err)
		}
		b.mu.Lock()
		delete(b.metas, id)
		b.mu.Unlock()
	}
	b.ReapedForget(doomed...)
	b.rolesForgotten(doomed)
	b.store.changes.mark(doomed...)
}

func (b *XwalBackend) CollectStump(stumpID string) error {
	return b.store.CollectStump(stumpID)
}

func (b *XwalBackend) Close() error {
	for _, f := range b.fence() {
		f.CloseAndSettle()
	}
	return b.store.Close()
}

func (b *XwalBackend) Abandon() error {
	for _, f := range b.fence() {
		f.Close()
	}
	if !b.store.syncs.flushWithin(abandonSyncBound) {
		slog.Warn("store abandon: deferred syncs still running past the bound; the root stays locked until they return", "bound", abandonSyncBound)
	}
	return b.store.trunks.Abandon()
}

func (b *XwalBackend) fence() []*Form {
	b.closed.Store(true)
	b.mu.Lock()
	forms := make([]*Form, 0, len(b.forms)+1)
	for _, f := range b.forms {
		forms = append(forms, f)
	}
	b.forms = map[string]*Form{}
	b.open = map[string]*ariaHandle{}
	b.metas = map[string]*metaCache{}
	b.mu.Unlock()
	b.modelsMu.Lock()
	for _, f := range b.reserved {
		forms = append(forms, f)
	}
	for _, f := range b.legacy {
		forms = append(forms, f)
	}
	b.reserved, b.legacy = nil, nil
	b.modelsMu.Unlock()
	return forms
}

func (b *XwalBackend) LoadedHeads() int { return b.store.LoadedHeads() }

func (b *XwalBackend) SweepUnmarkedNodes(remove bool) (SweepReport, error) {
	return b.store.trunks.SweepUnmarkedNodes(remove)
}

func (b *XwalBackend) PruneEmptyChannelDirs(dryRun bool) (ChannelDirPrune, error) {
	return b.store.trunks.PruneEmptyChannelDirs(dryRun)
}

func (b *XwalBackend) PendingRemovals() []PendingRemoval { return b.store.PendingRemovals() }

// Segment cache figures are process-wide: one segment file has one copy
// however many lineages read through it.
func (b *XwalBackend) SegmentCacheBytes() int64  { return SegmentCacheBytes() }
func (b *XwalBackend) SegmentCacheBudget() int64 { return SegmentCacheBudget() }
func (b *XwalBackend) SegmentCacheLoads() int64  { return SegmentCacheLoads() }

// SweepSegmentCache drops payload blocks nobody has read for `keep` sweeps.
func (b *XwalBackend) SweepSegmentCache(keep int64) (int, int64) {
	return SweepSegmentCache(keep)
}

// SweepCacheBudgets rides a daemon sweep rather than a clock of
// its own: a read must never block on eviction.
func (b *XwalBackend) SweepCacheBudgets() (dropped int, freed int64) {
	d1, f1 := b.irTree.Sweep()
	d2, f2 := b.transTree.Sweep()
	d3, f3 := SweepSegmentBudget()
	return d1 + d2 + d3, f1 + f2 + f3
}

func (b *XwalBackend) LastTS(id string) int64 {
	b.mu.Lock()
	ts, ok := b.lastTS[id]
	b.mu.Unlock()
	if ok {
		return ts
	}
	ts = b.store.LastTS(id)
	if ts == 0 {
		return 0
	}
	b.mu.Lock()
	if b.lastTS == nil {
		b.lastTS = map[string]int64{}
	}
	b.lastTS[id] = ts
	b.mu.Unlock()
	return ts
}

func (b *XwalBackend) wroteTo(ariaID string, at int64) {
	b.store.changes.mark(ariaID)
	b.mu.Lock()
	if b.lastTS == nil {
		b.lastTS = map[string]int64{}
	}
	if at > b.lastTS[ariaID] {
		b.lastTS[ariaID] = at
	}
	b.mu.Unlock()
}

func (b *XwalBackend) SetObservedForms(ariaID string, formIDs []string) {
	b.store.SetObservedForms(ariaID, formIDs)
}

func (b *XwalBackend) rowCacheFor(key, ch string) *fwtree.Cache[arialog.Entry[[]json.RawMessage]] {
	if c := b.transCaches[key]; c != nil {
		return c
	}
	c := NewIRCache[[]json.RawMessage](b.transTree, func(node string) arialog.Log[[]json.RawMessage] {
		return newXwalLog[[]json.RawMessage](b.store, node, ch, false)
	}, transEntrySize, transKey[[]json.RawMessage])
	b.transCaches[key] = c
	return c
}
