package figaro

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/mark"

	"go.opentelemetry.io/otel/attribute"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/livelog/aria"
	"github.com/jack-work/figaro/internal/methods"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/tokens"
	"github.com/jack-work/figaro/internal/tool"
	"github.com/jack-work/figaro/internal/toolout"
	"github.com/jack-work/figaro/internal/turns"
)

type eventType int

const (
	eventUserPrompt eventType = iota
	// A study mark rides the inbox so it lands between rounds; a direct append
	// from the RPC goroutine can split a tool_use from its tool_result.
	eventStudyMark
)

type promptSegment struct {
	sender    string
	principal string
	text      string
	notice    bool
	handoff   bool
	delivery  string
	handsFree bool
}

type event struct {
	typ eventType

	// id is unique within the inbox epoch; merged names the ids folded into this event.
	id     uint64
	at     int64
	merged []uint64

	studyMark *message.StudyMark
	studyLeft chan<- error

	text   string
	images []message.Content
	form   *rpc.FormInput
	// segments keeps who said what across a fold; text stays the joined form.
	segments []promptSegment
	resume   bool
	traces   []string
	keys     []string
	appended chan LogAppend
	entry    bool
}

// Config is the constructor input for NewAgent.
type Config struct {
	ID       string
	Provider provider.Provider
	// ProviderFactory rebinds the provider when system.provider changes; nil pins it.
	ProviderFactory ProviderFactory
	Tools           *tool.Registry
	Toolbox         Toolbox
	ToolboxIn       ToolboxFactory
	ReapIn          BoxReaper
	Projector       Projector
	Backend         store.Backend // nil = ephemeral
	CreatedAt       time.Time
	LastActive      time.Time
	// WokeBy names the RPC method restoring this aria from dormancy; empty for a birth.
	WokeBy string
	Spool  *Spool

	// Form is the in-memory view of the form channel, which is the durable truth. Closed by Kill.
	Form *form.State

	// Settings is nil-safe: accessors return built-in defaults.
	Settings *config.Loaded

	// UICache is the process-wide composed UI IR cache; nil gives a private unbounded node.
	UICache *aria.ComposedCache

	// SeedTurns fills an empty turn server from turns already materialized
	// elsewhere and returns the LT to compose from; nil, or false, composes
	// the whole log.
	SeedTurns func(id string, srv *aria.Server) (from uint64, ok bool)

	Models ModelCatalog

	Decider     methods.Asker
	DefaultForm func() form.Snapshot

	TellFailure func(FailureNotice)
	TurnEnded   func(TurnEnd)
}

type ModelCatalog interface {
	Snapshot() form.Snapshot
	Want(provider, model string)
}

type Agent struct {
	id string
	// provBind is written by the drain loop, read lock-free on RPC goroutines.
	provBind    atomic.Pointer[providerBinding]
	provFactory ProviderFactory
	models      ModelCatalog
	decider     methods.Asker
	defaultForm func() form.Snapshot
	tellFailure func(FailureNotice)
	turnEnded   func(TurnEnd)
	toolbox     atomic.Pointer[Toolbox]
	toolboxIn   ToolboxFactory
	reapIn      BoxReaper
	reaping     atomic.Bool
	reapSaid    map[string]string
	reaps       sync.WaitGroup
	life        context.Context
	proj        Projector
	// figLog is read directly and written through journal only; see journal.go.
	figLog  arialog.Log[message.Message]
	journal *journal
	// turnFirstLT is the LT of the record that opened the current turn; zero between turns.
	turnFirstLT uint64
	rowsMemory  *provider.RowsMemory
	streamCuts  int
	lengthCuts  int
	backend     store.Backend // nil = ephemeral
	form        *form.State
	settings    *config.Loaded // wire budget policy; nil-safe

	// Casts run on the caller's goroutine, so publishStudies refuses any set not
	// newer than studiesVersion: the mirror follows durable order, not arrival order.
	studiesMu      sync.Mutex
	capacityMu     sync.Mutex
	studiesVersion uint64

	inbox *Inbox

	// Intrinsic forms, addressed as `<id>/runtime` and `<id>/queue`.
	runtime *intrinsic
	queue   *intrinsic

	// Turn state, guarded by mu for Interrupt().
	turnCtx     context.Context
	turnCancel  context.CancelFunc
	resumeWait  context.CancelFunc
	turnRunning atomic.Bool // mirrors turnCancel != nil
	interrupted bool
	streaming   bool
	drained     bool
	hungUp      bool
	suspended   atomic.Bool
	halted      atomic.Bool
	turnReason  string
	turnSenders []promptSegment
	turnFault   error

	spool      *Spool
	spoolMu    sync.Mutex
	admitting  map[string]event
	spoolArmed bool
	spoolLast  []byte
	spoolStale bool

	takenMu sync.Mutex
	taken   map[string]*takenQua

	spoolWMu     sync.Mutex
	spoolPending []byte
	spoolDirty   bool
	spoolWriting bool
	spoolIdle    chan struct{}
	cut          *cutTurn

	mu   sync.RWMutex
	subs map[Notifier]struct{}
	// teardown runs after the drain loop exits; the hub unbind lives here.
	teardown []func()

	// turnStartLT is the main LT of the last figLog entry before this turn.
	// It must be an LT, not an entry count: main LTs are trunk-global.
	turnStartLT   uint64
	turnStartTurn uint64
	turnID        atomic.Uint64
	gov           *toolout.Governor
	lastEmit      time.Time
	argPartials   map[string]string
	turn          *turnState

	// regionMsgs is the open turn's decoded messages held across frames;
	// regionStart is the turnStartLT it belongs to, regionLast the highest LT folded in.
	regionMsgs  []message.Message
	regionStart uint64
	regionLast  uint64

	ariaSrv   *aria.Server
	hydrateMu sync.Mutex
	hydrated  atomic.Bool
	seedTurns func(id string, srv *aria.Server) (from uint64, ok bool)

	createdAt     time.Time
	lastActive    time.Time
	agentSince    time.Time
	wokeBy        string
	tokensIn      int
	tokensOut     int
	cacheRead     int
	cacheWrite    int
	messageCount  int
	turnCount     int
	metricsLT     uint64
	contextTokens int
	contextExact  bool
	model         string
	mantra        string
	cwd           string
	outfitName    string
	outfitVer     string

	cancel context.CancelFunc
	done   chan struct{}
}

func NewAgent(cfg Config) *Agent {
	if cfg.Backend == nil {
		panic("figaro.NewAgent: Backend is required -- there is no ephemeral aria (store.NewTestBackend in tests)")
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	createdAt := cfg.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	lastActive := cfg.LastActive
	if lastActive.IsZero() {
		lastActive = now
	}

	a := &Agent{
		id:          cfg.ID,
		provFactory: cfg.ProviderFactory,
		toolboxIn:   cfg.ToolboxIn,
		reapIn:      cfg.ReapIn,
		reapSaid:    map[string]string{},
		life:        ctx,
		proj:        cfg.Projector,
		backend:     cfg.Backend,
		form:        cfg.Form,
		settings:    cfg.Settings,
		models:      cfg.Models,
		decider:     cfg.Decider,
		defaultForm: cfg.DefaultForm,
		tellFailure: cfg.TellFailure,
		turnEnded:   cfg.TurnEnded,
		createdAt:   createdAt,
		lastActive:  lastActive,
		agentSince:  now,
		wokeBy:      cfg.WokeBy,
		spool:       cfg.Spool,
		rowsMemory:  &provider.RowsMemory{},
		cancel:      cancel,
		done:        make(chan struct{}),
	}

	a.figLog = a.newLog()
	a.journal = a.newJournal(a.figLog)
	repairInterruptedTail(a.figLog, a.id)
	if a.form == nil {
		a.form, _ = form.Open("")
	}
	a.bindProvider(cfg.Provider)
	a.bindToolbox(cfg.Toolbox, cfg.Tools)
	a.inbox = NewInbox(ctx)
	a.inbox.onPersist = a.persistSpool

	// The _meta sidecar is current after Backend.Open (healMeta folds the suffix).
	if !a.seedMetricsFromMeta() {
		a.refreshMetricsFrom(unwrapMessages(a.figLog.Read()))
	}

	a.ariaSrv = aria.NewServer()
	a.ariaSrv.BindCache(a.id, cfg.UICache)
	a.seedTurns = cfg.SeedTurns
	a.ariaSrv.Subscribe(func(p aria.Page) {
		p.Metrics = a.sessionMetrics()
		a.fanOut(rpc.Notification{JSONRPC: "2.0", Method: rpc.MethodAriaFrame, Params: p})
	})

	// Form transitions ride the same fanout as frames. The sink runs on the form's writer.
	if a.backend != nil {
		if err := a.backend.WatchForm(a.id, func(c store.Commit) {
			a.fanOut(rpc.Notification{JSONRPC: "2.0", Method: rpc.MethodFormDelta,
				Params: rpc.FormDelta{
					Schema: rpc.FormDeltaSchema, AriaID: a.id, Version: c.Version,
					Patch: c.Patch, At: time.Now().UnixMilli(),
					Origin: c.Origin.Tag(), Seq: c.Origin.Seq,
				}})
		}); err != nil {
			slog.Warn("watch form", "aria", a.id, "err", err)
		}
	}
	a.PublishModelFacts()

	a.openIntrinsics()
	a.resumeStudies()
	a.publishMetadata()
	go a.runWithRecovery(ctx)
	return a
}

// The backend owns the log instance and closes it; the agent never does.
func (a *Agent) newLog() arialog.Log[message.Message] {
	log, err := a.backend.OpenFigIR(a.id)
	if err != nil {
		// Falling back to memory would silently orphan the on-disk content.
		slog.Error("backend open failed: keeping previous log", "aria", a.id, "err", err)
		if a.figLog != nil {
			return a.figLog
		}
		return store.GuardIR(arialog.NewMemLog[message.Message]())
	}
	return log
}

func (a *Agent) ID() string { return a.id }

// dukeTitle is what this aria calls its end user.
func (a *Agent) dukeTitle() string {
	if t := a.formString(rpc.DukeTitleKey); t != "" {
		return t
	}
	return rpc.DefaultDukeTitle
}

func (a *Agent) formString(key string) string {
	if a.form == nil {
		return ""
	}
	raw, ok := a.form.Snapshot().Get(key)
	if !ok {
		return ""
	}
	var s string
	json.Unmarshal(raw, &s)
	return s
}

func (a *Agent) formInt(key string) int {
	if a.form == nil {
		return 0
	}
	raw, ok := a.form.Snapshot().Get(key)
	if !ok {
		return 0
	}
	var n int
	json.Unmarshal(raw, &n)
	return n
}

func (a *Agent) currentModel() string { return a.formString("system.model") }

func snapshotString(snapshot form.Snapshot, key string) string {
	raw, ok := snapshot.Get(key)
	if !ok {
		return ""
	}
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

// snapshotOutfit falls back to the pre-rename loadout keys.
func snapshotOutfit(snapshot form.Snapshot) (name, version string) {
	name = snapshotString(snapshot, "system.outfit_name")
	if name == "" {
		name = snapshotString(snapshot, "system.loadout_name")
	}
	version = snapshotString(snapshot, "system.outfit_version")
	if version == "" {
		version = snapshotString(snapshot, "system.loadout_version")
	}
	return name, version
}

func (a *Agent) wantModel(snapshot form.Snapshot) {
	if a.models == nil {
		return
	}
	a.models.Want(models.Subject(snapshot))
}

func (a *Agent) contextLimit() int {
	if a.models == nil {
		return 0
	}
	return models.ContextLimit(a.models.Snapshot(), a.Snapshot())
}

func (a *Agent) nodeLabel() string {
	var id string
	if a.backend != nil {
		id = a.backend.NodeID()
	}
	return a.settings.TelemetryNodeLabel(id)
}

// refreshMetrics runs at durable message boundaries, never on streaming deltas.
func (a *Agent) refreshMetrics() {
	a.mu.RLock()
	metricsLT := a.metricsLT
	in, out := a.tokensIn, a.tokensOut
	cacheRead, cacheWrite := a.cacheRead, a.cacheWrite
	messageCount, turnCount := a.messageCount, a.turnCount
	contextTokens, contextExact := a.contextTokens, a.contextExact
	a.mu.RUnlock()

	kind := form.KindOf(a.Snapshot())
	tail, hasTail := a.figLog.PeekTail()
	if metricsLT > 0 && (!hasTail || tail.LT < metricsLT) {
		a.refreshMetricsFrom(a.Context())
		return
	}
	for _, e := range a.figLog.ReadFrom(metricsLT+1, 0) {
		m := e.Payload
		if m.Usage != nil {
			in += m.Usage.InputTokens
			out += m.Usage.OutputTokens
			cacheRead += m.Usage.CacheReadTokens
			cacheWrite += m.Usage.CacheWriteTokens
			figOtel.AddTokens(context.Background(), m.Usage.InputTokens, m.Usage.OutputTokens,
				m.Usage.CacheReadTokens, m.Usage.CacheWriteTokens,
				attribute.String("provider", a.providerName()), attribute.String("model", a.currentModel()))
			contextTokens = tokens.ContextFromUsage(m.Usage)
			contextExact = true
		} else {
			contextTokens += tokens.EstimateMessage(m)
			contextExact = false
		}
		if !message.IsCeremonial(m) {
			messageCount++
		}
		if store.CountsAsTurn(m, kind) {
			turnCount++
		}
		metricsLT = e.LT
	}

	snapshot := a.Snapshot()
	model := snapshotString(snapshot, "system.model")
	a.wantModel(snapshot)

	a.mu.Lock()
	a.tokensIn = in
	a.tokensOut = out
	a.cacheRead = cacheRead
	a.cacheWrite = cacheWrite
	a.messageCount = messageCount
	a.turnCount = turnCount
	a.metricsLT = metricsLT
	a.contextTokens = contextTokens
	a.contextExact = contextExact
	a.model = model
	a.mantra = snapshotString(snapshot, "mantra")
	a.cwd = snapshotString(snapshot, "system.cwd")
	a.outfitName, a.outfitVer = snapshotOutfit(snapshot)
	a.mu.Unlock()
}

// seedMetricsFromMeta reports false when the sidecar cannot be trusted.
func (a *Agent) seedMetricsFromMeta() bool {
	meta, err := a.backend.Meta(a.id)
	if err != nil || meta == nil || meta.LastFigaroLT == 0 {
		return false
	}
	tail, ok := a.figLog.PeekTail()
	if !ok || tail.LT != meta.LastFigaroLT {
		return false
	}

	snapshot := a.Snapshot()
	model := snapshotString(snapshot, "system.model")
	a.wantModel(snapshot)

	a.mu.Lock()
	a.tokensIn = meta.TokensIn
	a.tokensOut = meta.TokensOut
	a.cacheRead = meta.CacheReadTokens
	a.cacheWrite = meta.CacheWriteTokens
	a.messageCount = meta.MessageCount
	a.turnCount = meta.TurnCount
	a.metricsLT = meta.LastFigaroLT
	a.contextTokens = meta.ContextTokens
	a.contextExact = meta.ContextExact
	// Form-owned fields come from the bound form, not the sidecar.
	a.model = model
	a.mantra = snapshotString(snapshot, "mantra")
	a.cwd = snapshotString(snapshot, "system.cwd")
	a.outfitName, a.outfitVer = snapshotOutfit(snapshot)
	a.mu.Unlock()
	return true
}

func (a *Agent) refreshMetricsFrom(msgs []message.Message) {
	in, out, cacheRead, cacheWrite := sumUsage(msgs)
	contextTokens, contextExact := tokens.ContextSize(msgs)
	turnCount := 0
	var metricsLT uint64
	kind := form.KindOf(a.Snapshot())
	for _, m := range msgs {
		if store.CountsAsTurn(m, kind) {
			turnCount++
		}
		if m.LogicalTime > metricsLT {
			metricsLT = m.LogicalTime
		}
	}
	snapshot := a.Snapshot()
	model := snapshotString(snapshot, "system.model")
	a.wantModel(snapshot)

	a.mu.Lock()
	a.tokensIn = in
	a.tokensOut = out
	a.cacheRead = cacheRead
	a.cacheWrite = cacheWrite
	a.messageCount = message.CountMessages(msgs)
	a.turnCount = turnCount
	a.metricsLT = metricsLT
	a.contextTokens = contextTokens
	a.contextExact = contextExact
	a.model = model
	a.mantra = snapshotString(snapshot, "mantra")
	a.cwd = snapshotString(snapshot, "system.cwd")
	a.outfitName, a.outfitVer = snapshotOutfit(snapshot)
	a.mu.Unlock()
}

func (a *Agent) SubmitPrompt(req rpc.QuaRequest) {
	_ = a.SubmitPromptFrom(context.Background(), req, "")
}

var errEmptyPrompt = errors.New("--stdin: stdin held no prompt")

// SubmitPromptFrom applies form input synchronously, so the caller learns of a refusal.
func (a *Agent) SubmitPromptFrom(ctx context.Context, req rpc.QuaRequest, sender string) error {
	_, err := a.submitPrompt(ctx, req, sender)
	return err
}

type LogAppend struct {
	Turn     uint64
	LT       uint64
	Err      error
	Repeated bool
}

func (a *Agent) submitPrompt(ctx context.Context, req rpc.QuaRequest, sender string) (LogAppend, error) {
	principal := authz.PrincipalText(authz.PrincipalOf(ctx))
	key, err := quaKey(req, principal)
	if err != nil {
		return LogAppend{}, err
	}
	claim, before, repeated, err := a.claimQua(ctx, key)
	if err != nil {
		return LogAppend{}, err
	}
	if repeated {
		before.Repeated = true
		return before, nil
	}
	got, took, err := a.takeQua(ctx, req, sender, principal, key)
	a.settleQua(key, claim, got, took)
	return got, err
}

func (a *Agent) takeQua(ctx context.Context, req rpc.QuaRequest, sender, principal, key string) (got LogAppend, took bool, err error) {
	evt, err := a.quaEvent(ctx, req, sender, principal, key)
	if err != nil {
		return LogAppend{}, false, err
	}
	if err := a.admit(ctx, evt); err != nil {
		return LogAppend{}, false, err
	}
	if !a.turnActive() {
		a.publishRuntime(rpc.RuntimeAccepted, "")
	}
	if evt.appended == nil {
		return LogAppend{}, true, nil
	}
	select {
	case got := <-evt.appended:
		return got, got.Err == nil, got.Err
	case <-ctx.Done():
		return LogAppend{}, true, ctx.Err()
	case <-a.done:
		return LogAppend{}, true, ErrStopping
	}
}

func (a *Agent) applyFormInput(patch form.Patch, ifVersion uint64) error {
	if ifVersion == 0 {
		_, err := a.backend.ApplyForm(a.id, patch)
		return err
	}
	_, err := a.backend.ApplyFormWrite(a.id, store.FormWrite{Patch: patch, IfVersion: ifVersion})
	return err
}

func trimExact(req rpc.QuaRequest) (rpc.QuaRequest, error) {
	req.Text = strings.TrimRight(req.Text, "\n")
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 {
		return req, errEmptyPrompt
	}
	return req, nil
}

func (a *Agent) quaEvent(ctx context.Context, req rpc.QuaRequest, sender, principal, key string) (event, error) {
	logged := a.isLog()
	if req.Exact && !logged {
		var err error
		if req, err = trimExact(req); err != nil {
			return event{}, err
		}
	}
	if !logged {
		text, err := a.rewriteInput(ctx, req.Text)
		if err != nil {
			return event{}, err
		}
		req.Text = text
	}
	images, err := promptImages(req.Images, req.Text, a.settings.InlineImageBudget())
	if err != nil {
		return event{}, err
	}
	if patch := a.combineFormInput(req.Form); !patch.IsIdentity() {
		if err := a.applyFormInput(patch, req.Form.IfVersion); err != nil {
			return event{}, err
		}
		a.form.Apply(patch)
	}
	evt := event{
		typ:    eventUserPrompt,
		text:   req.Text,
		images: images,
		keys:   []string{key},
	}
	if logged {
		evt.appended = make(chan LogAppend, 1)
		evt.entry = req.Exact
	}
	if req.TraceParent != "" {
		evt.traces = []string{req.TraceParent}
	}
	if req.Text != "" || evt.entry {
		evt.segments = []promptSegment{{sender: sender, principal: principal, text: req.Text, handsFree: req.HandsFree && !provider.FigaroSender(sender)}}
	}
	return evt, nil
}

func spoken(e event) bool {
	said := false
	for _, s := range e.segments {
		if s.text == "" {
			continue
		}
		if !s.handsFree {
			return false
		}
		said = true
	}
	return said
}

// promptIDs is the id plus every id folded into it: the set a turn stamp must cover.
func promptIDs(e event) []uint64 {
	if e.id == 0 {
		return nil
	}
	return append([]uint64{e.id}, e.merged...)
}

// QueuedPrompts reports what is still in flight; the departed live in the queue intrinsic.
func (a *Agent) QueuedPrompts(carriers bool) (string, []rpc.QueuedPrompt) {
	snap := a.inbox.Project()
	out := make([]rpc.QueuedPrompt, 0, len(snap.Items))
	for _, it := range snap.Items {
		if it.State != rpc.QueueStateQueued && it.State != rpc.QueueStateCommitting {
			continue
		}
		if !carriers && it.Text == "" {
			continue
		}
		out = append(out, rpc.QueuedPrompt{
			ID:        it.ID,
			Text:      it.Text,
			State:     it.State,
			At:        it.At,
			Merged:    it.Merged,
			HandsFree: it.HandsFree,
		})
	}
	return snap.Epoch, out
}

// turnActive is a lock-free point-in-time read.
func (a *Agent) turnActive() bool {
	return a.turnRunning.Load()
}

// Interrupt aborts the current turn and keeps the queue.
func (a *Agent) Interrupt() { a.Hangup(rpc.QueueKeep) }

func (a *Agent) Halt() bool {
	a.spoolMu.Lock()
	a.halted.Store(true)
	a.cut = nil
	a.spoolMu.Unlock()
	a.suspended.Store(true)
	stopped := a.Hangup(rpc.QueueKeep).Stopped
	a.persistSpool()
	a.FlushSpool()
	return stopped
}

func (a *Agent) Drain() {
	a.suspend(false)
}

func (a *Agent) Cut() {
	a.suspend(true)
}

func (a *Agent) suspend(cutTools bool) {
	a.suspended.Store(true)
	a.mu.Lock()
	cancel := a.turnCancel
	endWait := a.resumeWait
	switch {
	case cancel == nil:
	case cutTools || a.streaming:
		a.interrupted = true
	default:
		a.drained = true
		cancel = nil
	}
	a.mu.Unlock()
	if endWait != nil {
		endWait()
	}
	if cancel != nil {
		cancel()
	}
}

// Hangup aborts the current turn and reports what became of the queue.
func (a *Agent) Hangup(disposition rpc.QueueDisposition) rpc.InterruptResponse {
	resp := rpc.InterruptResponse{OK: true, Epoch: a.inbox.Epoch()}

	if disposition == rpc.QueueClear {
		for _, e := range a.inbox.DrainUserPrompts() {
			e.ack(LogAppend{Err: errDroppedBeforeAppend})
			resp.Queue = append(resp.Queue, rpc.QueuedPrompt{
				ID:        e.id,
				Text:      e.text,
				State:     rpc.QueueStateQueued,
				At:        e.at,
				Merged:    e.merged,
				Form:      e.form,
				HandsFree: spoken(e),
			})
		}
		resp.Cleared = true
	}

	a.mu.Lock()
	if a.turnCancel == nil {
		a.mu.Unlock()
		if !resp.Cleared {
			_, resp.Queue = a.QueuedPrompts(true)
		}
		return resp
	}
	a.interrupted = true
	a.hungUp = true
	resp.Stopped = true
	cancel := a.turnCancel
	a.mu.Unlock()
	if !resp.Cleared {
		if !a.isLog() {
			a.inbox.CoalesceUserPromptRuns()
		}
		_, resp.Queue = a.QueuedPrompts(true)
	}
	cancel()
	return resp
}

func (a *Agent) Context() []message.Message {
	return unwrapMessages(a.figLog.Read())
}

// appendMsg stamps the in-flight turn id; every durable message write goes through here.
func (a *Agent) appendMsg(m message.Message) (arialog.Entry[message.Message], error) {
	m.TurnID = a.turnID.Load()
	return a.writer().Append(arialog.Entry[message.Message]{Payload: m})
}

// openTurn seeds from the log on first use, so a forked child continues its parent's numbering.
func (a *Agent) openTurn() {
	if a.turnID.Load() == 0 {
		a.turnID.Store(a.seedTurnID())
	}
	a.turnID.Add(1)
}

// seedTurnID walks the log only when the tail carries no id (pre-prompt records only).
func (a *Agent) seedTurnID() uint64 {
	if id := a.tailTurnID(); id != 0 {
		return id
	}
	return turns.StampIDs(unwrapMessages(a.figLog.Read()))
}

func (a *Agent) tailTurnID() uint64 {
	tail, ok := a.figLog.PeekTail()
	if !ok {
		return 0
	}
	if tail.Payload.TurnID != 0 {
		return tail.Payload.TurnID
	}
	id, _ := store.TurnAtLT(a.figLog, tail.LT)
	return id
}

// unwrapMessages stamps LT and, for entries predating turn ids, a derived TurnID.
func unwrapMessages(entries []arialog.Entry[message.Message]) []message.Message {
	if len(entries) == 0 {
		return nil
	}
	out := make([]message.Message, len(entries))
	for i, e := range entries {
		out[i] = e.Payload
		out[i].LogicalTime = e.LT
	}
	turns.StampIDs(out)
	return out
}

type Notifier interface {
	Notify(method string, params any) error
}

// Subscribe returns an unsubscribe func.
func (a *Agent) Subscribe(n Notifier) func() {
	a.mu.Lock()
	if a.subs == nil {
		a.subs = make(map[Notifier]struct{})
	}
	a.subs[n] = struct{}{}
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		delete(a.subs, n)
		a.mu.Unlock()
	}
}

func (a *Agent) Info() FigaroInfo {
	a.mu.RLock()
	state := "idle"
	switch {
	case a.suspended.Load() && !a.turnRunning.Load():
		state = StateSuspended
	case !a.inbox.Quiet():
		state = "active"
	}
	info := FigaroInfo{
		ID:               a.id,
		State:            state,
		Provider:         a.providerName(),
		Model:            a.model,
		MessageCount:     a.messageCount,
		TokensIn:         a.tokensIn,
		TokensOut:        a.tokensOut,
		CacheReadTokens:  a.cacheRead,
		CacheWriteTokens: a.cacheWrite,
		ContextTokens:    a.contextTokens,
		ContextExact:     a.contextExact,
		CreatedAt:        a.createdAt,
		LastActive:       a.lastActive,
		AgentSince:       a.agentSince,
		WokeBy:           a.wokeBy,
		Mantra:           a.mantra,
		Cwd:              a.cwd,
		OutfitName:       a.outfitName,
		OutfitVersion:    a.outfitVer,
		LastFigaroLT:     a.metricsLT,
	}
	a.mu.RUnlock()
	info.ContextLimit = a.contextLimit()
	return info
}

func (a *Agent) sessionMetrics() *aria.Metrics {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return &aria.Metrics{
		ContextTokens:    a.contextTokens,
		ContextExact:     a.contextExact,
		TokensIn:         a.tokensIn,
		TokensOut:        a.tokensOut,
		CacheReadTokens:  a.cacheRead,
		CacheWriteTokens: a.cacheWrite,
		Mantra:           a.mantra,
	}
}

// OnTeardown runs fn after the drain loop exits; the hub endpoint must outlive the agent.
func (a *Agent) OnTeardown(fn func()) {
	if fn == nil {
		return
	}
	a.mu.Lock()
	a.teardown = append(a.teardown, fn)
	a.mu.Unlock()
}

func (a *Agent) Kill() {
	a.cancel()
	<-a.done
	a.FlushSpool()

	a.mu.Lock()
	a.subs = nil
	teardown := a.teardown
	a.teardown = nil
	a.mu.Unlock()

	// Release the sealed section's bytes to the shared UI budget.
	if a.ariaSrv != nil {
		a.ariaSrv.ReleaseCache()
	}

	for _, fn := range teardown {
		fn()
	}
	a.reaps.Wait()
	a.toolbox.Swap(nil).close()

	if a.form != nil {
		if err := a.form.Close(); err != nil {
			slog.Error("form close", "aria", a.id, "err", err)
		}
	}

}

func (a *Agent) runWithRecovery(ctx context.Context) {
	defer close(a.done)

	for {
		if !a.actProtected(ctx) {
			return
		}
		select {
		case <-ctx.Done():
			return
		default:
		}

		a.rowsMemory = &provider.RowsMemory{}
		a.mu.Lock()
		a.figLog = a.newLog()
		a.journal = a.newJournal(a.figLog)
		if a.turnCancel != nil {
			a.turnCancel()
			a.turnCancel = nil
		}
		a.turnCtx = nil
		a.interrupted = false
		a.mu.Unlock()
		if _, err := a.repairTurnTail(); err != nil {
			slog.Error("repair turn tail after panic", "aria", a.id, "err", err)
		}
		repairInterruptedTail(a.figLog, a.id)
		a.refreshMetrics()

		crashMsg := "agent crashed and was restarted"
		if a.backend != nil {
			crashMsg += "; context restored from last checkpoint"
		} else {
			crashMsg += "; context lost"
		}
		a.reconcileAriaServer()
		a.finishTurn("error: " + crashMsg)

		slog.Error("restarted after panic", "aria", a.id)
	}
}

func (a *Agent) reconcileAriaServer() {
	a.hydrate()
	oldLast := a.ariaSrv.LastTurn()
	hadOpen := a.ariaSrv.HasOpen()
	history := a.materializeTurns()
	// Never shrink materialized state: this runs on error paths whose only truth
	// is figLog, which may be a transient fallback.
	shorter := len(history) == 0 || history[len(history)-1].ID < oldLast
	if oldLast > 0 && shorter {
		newLast := uint64(0)
		if len(history) > 0 {
			newLast = history[len(history)-1].ID
		}
		slog.Warn("reconcileAriaServer: refusing to shrink history",
			"aria", a.id, "old_last_turn", oldLast, "new_last_turn", newLast)
		if hadOpen {
			a.ariaSrv.Abandon()
		}
		return
	}
	a.ariaSrv.Restore(history)
	for _, t := range history {
		if t.ID <= oldLast {
			continue
		}
		a.fanOut(rpc.Notification{
			JSONRPC: "2.0",
			Method:  rpc.MethodAriaFrame,
			Params: aria.Page{
				Parts:   []aria.TurnPart{{Turn: t}},
				Metrics: a.sessionMetrics(),
			},
		})
	}
}

func (a *Agent) actProtected(ctx context.Context) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {

			stack := make([]byte, 4096)
			n := runtime.Stack(stack, false)
			slog.Error("panic", "aria", a.id, "panic", r, "stack", string(stack[:n]))
			panicked = true
		}
	}()

	a.act(ctx)
	return false
}

func (a *Agent) act(ctx context.Context) {
	for {
		evt, ok := a.inbox.Recv()
		if !ok {
			return
		}
		if evt.typ == eventUserPrompt && a.suspended.Load() {
			a.inbox.Prepend([]event{evt})
			return
		}
		switch evt.typ {
		case eventUserPrompt:
			batch := []event{evt}
			if !a.isLog() {
				batch = append(batch, a.inbox.TakeReadyUserPrompts()...)
			}
			merged, ok := mergePromptEvents(batch)
			if !ok {
				continue
			}
			slog.Debug("event UserPrompt", "aria", a.id,
				"text", truncLog(merged.text, 60), "folded", len(batch))
			a.runTurn(ctx, merged)
		case eventStudyMark:
			a.serviceStudyMark(evt)
		}
	}
}

// serviceSets drains study marks at a round boundary, where a user record is legal.
func (a *Agent) serviceSets() bool {
	evts := a.inbox.TakeReadySet()
	for _, evt := range evts {
		a.serviceStudyMark(evt)
	}
	return len(evts) > 0
}

// applyFormPatch is safe off the drain loop: the durable write is serialized by
// the form's actor and the in-memory bound form applies by CAS over an immutable snapshot.
func (a *Agent) applyFormPatch(patch message.Patch, ifVersion uint64, assert bool, kind string) (uint64, message.Patch, error) {
	intent := store.Ensure
	if assert {
		intent = store.Assert
	}
	v, err := a.writeForm(store.FormWrite{Patch: patch, IfVersion: ifVersion, Intent: intent}, kind)
	return v.Version, v.Applied, err
}

func (a *Agent) writeForm(w store.FormWrite, kind string) (store.FormVerdict, error) {
	slog.Debug("event "+kind, "aria", a.id, "entries", len(w.Patch.Entries()))
	var verdict store.FormVerdict
	if a.backend != nil {
		v, err := a.backend.ApplyFormWrite(a.id, w)
		if err != nil {
			slog.Error(kind+" form append", "aria", a.id, "err", err)
			return v, err
		}
		verdict = v
	} else {
		msg := message.Message{
			Role:      message.RoleInput,
			Patches:   []message.Patch{w.Patch},
			Timestamp: time.Now().UnixMilli(),
		}
		if _, err := a.appendMsg(msg); err != nil {
			slog.Error(kind+" append", "aria", a.id, "err", err)
			return verdict, err
		}
		verdict.Applied = w.Patch
	}
	if verdict.Duplicate {
		return verdict, nil
	}
	// Publish what the writer actually wrote, not the requested bytes.
	a.form.Apply(verdict.Applied)
	a.refreshMetrics()
	a.publishMetadata()
	a.PublishModelFacts()
	return verdict, nil
}

// formAccessor is nil for an unopenable form; the provider then falls back to inline IR patches.
func (a *Agent) formAccessor() provider.Form {
	if _, err := a.backend.FormVersion(a.id); err != nil {
		slog.Warn("form patches (transitions disabled this turn)", "aria", a.id, "err", err)
		return nil
	}
	return formView{backend: a.backend, id: a.id}
}

func (a *Agent) studyAccessors() map[string]provider.Form {
	return studyAccessors(a.backend, StudiesFromSnapshot(a.form.Snapshot()))
}

func studyAccessors(backend any, ids []string) map[string]provider.Form {
	sb, ok := backend.(studiedBackend)
	if !ok || len(ids) == 0 {
		return nil
	}
	out := make(map[string]provider.Form, len(ids))
	for _, fid := range ids {
		s, err := sb.Studied(fid)
		if err != nil {
			continue
		}
		out[fid] = studiedView{s}
	}
	return out
}

type studiedBackend interface {
	Studied(sourceFormID string) (*store.Studied, error)
}

type studiedView struct{ s *store.Studied }

func (v studiedView) PatchesBetween(after, upTo uint64) ([]message.Patch, error) {
	ps, err := v.s.PatchesBetween(after, upTo)
	if err != nil {
		return nil, err
	}
	out := make([]message.Patch, len(ps))
	for i := range ps {
		out[i] = ps[i].Patch
	}
	return out, nil
}

func (v studiedView) StateAt(version uint64) (form.Snapshot, bool) {
	snap, err := v.s.StateAt(version)
	if err != nil {
		return form.Snapshot{}, false
	}
	return snap, true
}

// formView answers absolute patch ranges from the store, holding no position.
type formView struct {
	backend store.Backend
	id      string
}

func (v formView) PatchesBetween(after, upTo uint64) ([]message.Patch, error) {
	ps, err := v.backend.FormPatchesBetween(v.id, after, upTo)
	if err != nil {
		slog.Debug("form patches between", "form", v.id, "after", after, "upTo", upTo, "err", err)
		return nil, err
	}
	if len(ps) == 0 {
		return nil, nil
	}
	out := make([]message.Patch, len(ps))
	for i := range ps {
		out[i] = ps[i].Patch
	}
	return out, nil
}

type formStater interface {
	FormStateAt(ariaID string, version uint64) (form.Snapshot, error)
}

func (v formView) StateAt(version uint64) (form.Snapshot, bool) {
	fs, ok := v.backend.(formStater)
	if !ok {
		return form.Snapshot{}, false
	}
	snap, err := fs.FormStateAt(v.id, version)
	if err != nil {
		slog.Debug("form state at", "form", v.id, "version", version, "err", err)
		return form.Snapshot{}, false
	}
	return snap, true
}

// endTurn commits the live unit and signals idle.
func (a *Agent) endTurn(reason string) {
	a.refreshMetrics()
	a.emitCommit()
	a.finishTurn(reason)
}

// endTurnDiscarding drops the live unit: the assistant message never reached figLog,
// and committing it would show content the next turn regenerates.
func (a *Agent) endTurnDiscarding(reason string) {
	a.refreshMetrics()
	a.abandonLive()
	a.finishTurn(reason)
}

func (a *Agent) finishTurn(reason string) {
	a.turnReason = reason
	a.recordFailure(reason)
	handoff := a.turnAskedForHandoff()
	a.tellSenders(reason)
	// asm holds the whole streamed reply; an idle aria must not keep it.
	if a.turn != nil {
		a.turn.asm = nil
	}

	// Close open tool calls before announcing turn.done, or a fork or read between
	// the announcement and the next message sees an invoke with no result.
	if a.backend != nil {
		if n, err := a.backend.CloseOpenToolCalls(a.id); err != nil {
			slog.Error("close open tool calls at turn end", "aria", a.id, "err", err)
		} else if n > 0 {
			slog.Info("closed open tool calls at turn end", "aria", a.id, "calls", n)
		}
	}
	// A failed turn belongs in the durable log, not only on the watching terminal.
	if strings.HasPrefix(reason, "error:") {
		slog.Error("turn failed", "aria", a.id, "reason", strings.TrimSpace(strings.TrimPrefix(reason, "error:")))
	}
	var lts []uint64
	if a.turnFirstLT > 0 && a.figLog != nil {
		if last, _ := a.figLog.ReadPage(0, ^uint64(0), 1); len(last) > 0 {
			lts = []uint64{a.turnFirstLT, last[0].LT}
		}
	}
	a.settleCut(reason)
	a.stampSealDeltas()
	a.ariaSrv.Seal(lts)
	a.retireIfFull()
	a.reportTurnEnd(reason, handoff)
	idle := a.inbox.IsIdle()
	a.mu.Lock()
	a.lastActive = time.Now()
	a.mu.Unlock()
	a.fanOut(rpc.Notification{
		JSONRPC: "2.0",
		Method:  rpc.MethodTurnDone,
		Params:  rpc.DoneEntry{Reason: reason, Idle: &idle},
	})
	// The runtime intrinsic carries the same fact as turn.done in a resyncable form.
	a.publishRuntime(rpc.RuntimeIdle, reason)

	a.publishMetadata()
}

func (a *Agent) retireIfFull() {
	snap := a.Snapshot()
	r, err := store.RetirementOf(snap)
	if err != nil {
		slog.Warn("system.retirement ignored", "aria", a.id, "err", err)
		return
	}
	if !r.Set() || r.Succeeds() || store.RetiredIn(snap) {
		return
	}
	a.mu.RLock()
	used, exact, created := a.contextTokens, a.contextExact, a.createdAt.UnixMilli()
	a.mu.RUnlock()
	threshold := r.Threshold(a.contextLimit())
	if !exact || threshold <= 0 || used < threshold {
		return
	}
	if meta, _ := a.backend.Meta(a.id); meta != nil && meta.CreatedAtMS > 0 {
		created = meta.CreatedAtMS
	}
	if _, _, err := a.applyFormPatch(store.RetirePatch(store.RetiredContext, created, r.TTL, time.Now()), 0, false, "retire"); err != nil {
		slog.Error("retire at the context threshold", "aria", a.id, "err", err)
		return
	}
	slog.Info("retired at the context threshold", "aria", a.id, "context", used, "threshold", threshold, "ttl", r.TTL)
}

func (a *Agent) publishMetadata() {
	a.mu.RLock()
	mine := store.AriaMeta{
		MessageCount:     a.messageCount,
		TurnCount:        a.turnCount,
		TokensIn:         a.tokensIn,
		TokensOut:        a.tokensOut,
		CacheReadTokens:  a.cacheRead,
		CacheWriteTokens: a.cacheWrite,
		Provider:         a.providerName(),
		Model:            a.model,
		Mantra:           a.mantra,
		Cwd:              a.cwd,
		OutfitName:       a.outfitName,
		OutfitVersion:    a.outfitVer,
		ContextTokens:    a.contextTokens,
		ContextExact:     a.contextExact,
		CreatedAtMS:      a.createdAt.UnixMilli(),
		LastFigaroLT:     a.metricsLT,
	}
	a.mu.RUnlock()
	if err := a.backend.UpdateMeta(a.id, func(m *store.AriaMeta) {
		life, unreaped := m.Lifetime(), m.Unreaped
		*m = mine
		m.SetLifetime(life)
		m.Unreaped = unreaped
	}); err != nil {
		slog.Warn("write aria meta", "aria", a.id, "err", err)
	}
}

func (a *Agent) toolDefs(snap form.Snapshot) []provider.Tool {
	reg := a.tools()
	if reg == nil {
		return nil
	}
	allowed := toolsAllowed(snap)
	var defs []provider.Tool
	for _, t := range reg.List() {
		if allowed.allows(t.Name()) {
			defs = append(defs, provider.Tool{Name: t.Name(), Description: t.Description(), Parameters: t.Parameters()})
		}
	}
	return defs
}

func (a *Agent) fanOut(n rpc.Notification) {
	a.mu.RLock()
	ctx := a.turnCtx
	subs := make([]Notifier, 0, len(a.subs))
	for sub := range a.subs {
		subs = append(subs, sub)
	}
	a.mu.RUnlock()

	if ctx == nil {
		ctx = context.Background()
	}
	slog.DebugContext(ctx, "rpc notify", "aria", a.id, "method", n.Method, "params", n.Params)
	mark.Mark("fanout", "aria", a.id, "method", n.Method)

	for _, sub := range subs {
		if err := sub.Notify(n.Method, n.Params); err != nil {
			slog.Warn("notify subscriber", "aria", a.id, "err", err)
		}
	}
}

func truncLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func sumUsage(msgs []message.Message) (in, out, cacheRead, cacheWrite int) {
	for _, m := range msgs {
		if m.Usage != nil {
			in += m.Usage.InputTokens
			out += m.Usage.OutputTokens
			cacheRead += m.Usage.CacheReadTokens
			cacheWrite += m.Usage.CacheWriteTokens
		}
	}
	return in, out, cacheRead, cacheWrite
}

// DeleteQueued reports rejections as results, not errors.
func (a *Agent) DeleteQueued(epoch string, ids []uint64, all bool) (string, []rpc.QueueResult) {
	return a.inbox.DeletePrompts(epoch, ids, all)
}

// UpdateQueued rewrites one queued message's text.
func (a *Agent) UpdateQueued(epoch string, id uint64, text string) (string, rpc.QueueResult) {
	return a.inbox.UpdatePrompt(epoch, id, text)
}

// BoundFormAccessorFor and StudyAccessorsFor serve the fig IR write path, which has
// no agent; an entry must translate the same way whether it lands through a
// daemon, a repair, or a study sweep.
func BoundFormAccessorFor(backend store.Backend, ariaID string) provider.Form {
	if backend == nil {
		return nil
	}
	if _, err := backend.FormVersion(ariaID); err != nil {
		return nil
	}
	return formView{backend: backend, id: ariaID}
}

func StudyAccessorsFor(backend store.Backend, ariaID string) map[string]provider.Form {
	snap, err := backend.FormState(ariaID)
	if err != nil {
		return nil
	}
	return studyAccessors(backend, StudiesFromSnapshot(snap))
}

func (v formView) WalkStudies(after uint64) provider.StudyWalk {
	b, ok := v.backend.(interface {
		WalkStudyRows(ariaID string, after uint64) *store.StudyWalk
	})
	if !ok {
		return nil
	}
	return &healingWalk{StudyWalk: b.WalkStudyRows(v.id, after), view: v, unserved: map[string]uint64{}}
}

type healingWalk struct {
	*store.StudyWalk
	view     formView
	healed   uint64
	unserved map[string]uint64
}

func (w *healingWalk) Window(fid string, after uint64, upTo arialog.Entry[message.Message]) (ps []message.Patch, changes int, resync, ok bool) {
	if ps, changes, resync, ok = w.StudyWalk.Window(fid, after, upTo); ok {
		delete(w.unserved, fid)
		return ps, changes, resync, true
	}
	stamp := upTo.StudyVersions[fid]
	if tried, known := w.unserved[fid]; known && tried == stamp && w.healed != upTo.LT {
		return nil, 0, false, false
	}
	if w.healed != upTo.LT {
		w.healed = upTo.LT
		w.view.healRow(upTo)
		w.See(upTo)
	}
	if ps, changes, resync, ok = w.StudyWalk.Window(fid, after, upTo); !ok {
		w.unserved[fid] = stamp
	}
	return ps, changes, resync, ok
}

func (v formView) healRow(e arialog.Entry[message.Message]) {
	fb, ok := v.backend.(formdelta.Backend)
	if !ok {
		return
	}
	log, err := v.backend.OpenFigIR(v.id)
	if err != nil {
		return
	}
	if err := formdelta.RecordDelivered(fb, v.id, log, e); err != nil {
		slog.Debug("study rows: a record's row is not written yet", "aria", v.id, "lt", e.LT, "err", err)
	}
}
