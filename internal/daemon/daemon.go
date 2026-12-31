package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"text/template"
	"time"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/hush/managed"

	"github.com/jack-work/figaro/internal/decide"
	"github.com/jack-work/figaro/internal/modelcat"
	"github.com/jack-work/figaro/internal/provider/routed"
	"github.com/jack-work/figaro/internal/relay"
	"github.com/jack-work/figaro/internal/workerpool"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/activation"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/figaro/wire"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/mark"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/progress"
	providerPkg "github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/sdnotify"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/toolcgroup"
	"github.com/jack-work/figaro/sdk"
)

const lockHandoff = 10 * time.Second

// lockStore returns the flock handle that admits one angelus per store; closing it
// releases the lock.
func lockStore(ctx context.Context, answers func() bool, status func(string)) (*os.File, error) {
	return lockStoreWithin(ctx, lockHandoff, os.Stderr, answers, status)
}

var errStoreHeld = errors.New("another angelus already owns this store")

func lockStoreWithin(ctx context.Context, handoff time.Duration, notice io.Writer, answers func() bool, status func(string)) (*os.File, error) {
	f, err := boot.OpenStoreLock(boot.StoreLockPath())
	if err != nil {
		return nil, err
	}
	var deadline time.Time
	saidHandoff, waitingOn := false, ""
	for {
		if boot.TryStoreLock(f, boot.StoreLockAngelus) {
			return f, nil
		}
		if answers() {
			f.Close()
			return nil, errStoreHeld
		}
		h := boot.DescribeStoreLockHolder(f)
		if status != nil && !h.Angelus() {
			deadline = time.Time{}
			if h.Who != waitingOn {
				waitingOn = h.Who
				fmt.Fprintf(notice, "angelus: the store lock is held by %s, which is not an angelus; waiting until it is released\n", h.Who)
				status("waiting for the store lock held by " + h.Who)
			}
		} else {
			if deadline.IsZero() {
				deadline = time.Now().Add(handoff)
			}
			if time.Now().After(deadline) {
				f.Close()
				return nil, errStoreHeld
			}
			if !saidHandoff {
				saidHandoff = true
				fmt.Fprintf(notice, "angelus: nothing answers on %s and the store lock is held by %s; waiting up to %s for it to be released\n",
					boot.AngelusSocketPath(), h.Who, handoff)
			}
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func incumbentAnswersOn(sockets *activation.Sockets) func() bool {
	if sockets.Active() {
		return func() bool { return false }
	}
	return incumbentAnswers
}

func incumbentAnswers() bool {
	c, err := sdk.DialAngelus(transport.UnixEndpoint(boot.AngelusSocketPath()))
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func claimThenKeepHushAlive(ctx context.Context, keepAlive func(context.Context, *managed.Hush, bool)) func(*managed.Hush) {
	return func(h *managed.Hush) {
		claimed := claimHushAgent(h)
		go keepAlive(ctx, h, claimed)
	}
}

func claimHushAgent(h *managed.Hush) bool {
	if err := boot.ClaimHushAgent(h.Mode(), h.Config().RuntimeDir); err != nil {
		slog.Warn("hush keep-alive: could not advertise the agent", "err", err)
		return false
	}
	return true
}

func keepHushAlive(ctx context.Context, h *managed.Hush, claimed bool) {
	interval := hushKeepAliveInterval(boot.HushAgentTTL())
	// Claim only after the agent answers: a claim written earlier names a
	// socket that may never exist.
	claim := func() {
		if !claimed {
			claimed = claimHushAgent(h)
		}
	}
	if err := boot.ReviveHushAgent(ctx, h); err != nil {
		slog.Warn("hush keep-alive: initial ensure failed", "err", err)
	} else {
		claim()
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	claimCheck := time.NewTicker(hushClaimCheck)
	defer claimCheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-claimCheck.C:
			if _, err := os.Stat(boot.HushClaimPath()); claimed && errors.Is(err, fs.ErrNotExist) {
				claimed = false
				slog.Warn("hush keep-alive: the agent claim was removed; claiming again")
				claim()
			}
		case <-t.C:
			renewed, err := boot.RenewHushAgent(ctx, h, 2*interval)
			if err != nil {
				slog.Warn("hush keep-alive: renewal failed", "err", err)
				continue
			}
			if renewed {
				slog.Info("hush keep-alive: replaced the agent before its deadline")
			}
			claim()
		}
	}
}

const hushClaimCheck = 2 * time.Second

func hushKeepAliveInterval(ttl time.Duration) time.Duration {
	return min(max(ttl/3, time.Second), 5*time.Minute)
}

// applyStoreSettings must run before the backend opens: the store reads its bounds
// at open.
func applyStoreSettings(loaded *config.Loaded) {
	store.SetFormLinger(loaded.ActorLinger())
	store.SetHandleIdle(loaded.HandleIdle())
	store.SetPatchWindow(loaded.FormPatchWindow())
	store.SetPatchWindowBytes(loaded.FormPatchWindowBytes())
	store.SetCheckpointDefaults(loaded.Checkpoints())
	store.SetRetentionDefault(loaded.Config.Store.RetentionMode)
	if n, set := loaded.SegmentCacheBytes(); set {
		store.SetSegmentCacheBudget(n)
	}
}

// applyCacheSettings applies only what the config file says; the store bounds
// itself at construction.
func applyCacheSettings(loaded *config.Loaded, backend any) bool {
	w, ok := backend.(interface {
		SetIRWindow(int)
		SetIRBudget(int)
		SetTranslationBudget(int)
	})
	if !ok {
		return false
	}
	if n := loaded.IRWindow(); n > 0 {
		w.SetIRWindow(n)
	}
	if n, set := loaded.IRWindowBytes(); set {
		w.SetIRBudget(n)
	}
	if n, set := loaded.TranslationWindowBytes(); set {
		w.SetTranslationBudget(n)
	}
	return true
}

func armMemoryLimit(loaded *config.Loaded) {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	limit := loaded.SoftLimitBytes()
	if limit <= 0 {
		return
	}
	debug.SetMemoryLimit(limit)
	slog.Info("daemon memory limit armed", "soft_limit_bytes", limit)
}

func ariaBackend(loaded *config.Loaded) (store.Backend, error) {
	root := boot.AriaRoot()
	b, err := store.NewXwalBackend(root, loaded.SegmentSize())
	if err != nil {
		return nil, err
	}
	// The one place the trunk capability is decided.
	if err := wire.Install(b.Store(), root, wire.Capabilities{Trunks: loaded.Trunks()}); err != nil {
		return nil, err
	}
	sweepNodes(loaded, b)
	return b, nil
}

type nodeSweeper interface {
	SweepUnmarkedNodes(remove bool) (store.SweepReport, error)
}

func sweepNodes(loaded *config.Loaded, b nodeSweeper) {
	mode, err := loaded.NodeSweep()
	if err != nil {
		slog.Error("node sweep not run: bad [store] node_sweep", "err", err)
		return
	}
	if mode == config.RetentionOff {
		return
	}
	if _, err := b.SweepUnmarkedNodes(mode == config.RetentionOn); err != nil {
		slog.Error("node sweep failed; serving anyway", "err", err)
	}
}

func modelsForm(backend store.Backend) *store.Form {
	b, ok := backend.(interface{ ModelsForm() (*store.Form, error) })
	if !ok {
		return nil
	}
	f, err := b.ModelsForm()
	if err != nil {
		slog.Error("models: the catalog form will not open; keeping it in memory", "err", err)
		return nil
	}
	if err := modelcat.Import(f, filepath.Join(boot.CacheDir(), "models.json")); err != nil {
		slog.Warn("models: import the old cache", "err", err)
	}
	return f
}

func planUsageForm(backend store.Backend) *store.Form {
	b, ok := backend.(interface{ PlanUsageForm() (*store.Form, error) })
	if !ok {
		return nil
	}
	f, err := b.PlanUsageForm()
	if err != nil {
		slog.Error("models: the plan usage form will not open; keeping it in memory", "err", err)
		return nil
	}
	return f
}

func buildDecider(loaded *config.Loaded) (*decide.Engine, error) {
	return decide.New(func(provider string) (decide.Target, error) {
		up, err := relay.Resolve(loaded, provider)
		if err != nil {
			return decide.Target{}, err
		}
		return decideTarget(up, loaded.ProviderSendsFigaroID(provider)), nil
	}), nil
}

func decideTarget(up relay.Upstream, sendFigaroID bool) decide.Target {
	return decide.Target{
		BaseURL:      up.Base(),
		Auth:         up.Credential(),
		SendFigaroID: sendFigaroID,
		Headers: func(path string) map[string]string {
			return up.Headers(routed.TransportForPath(path))
		},
	}
}

func buildProviderFactory(loaded *config.Loaded, formTmpls *template.Template, backend store.Backend) angelus.ProviderFactory {
	build := buildProvider(loaded, formTmpls, backend)
	return func(providerName string, knobs providerPkg.Knobs) (providerPkg.Provider, error) {
		p, err := build(providerName, knobs)
		if err != nil {
			return nil, err
		}
		registerOnAppend(backend, p)
		return p, nil
	}
}

func buildProvider(loaded *config.Loaded, formTmpls *template.Template, backend store.Backend) angelus.ProviderFactory {
	return func(providerName string, knobs providerPkg.Knobs) (providerPkg.Provider, error) {
		reg := providerPkg.Lookup(providerName)
		if reg == nil {
			return nil, fmt.Errorf("unknown provider: %q", providerName)
		}
		resolver, err := boot.BuildResolver(loaded, providerName)
		if err != nil {
			return nil, err
		}
		var openTranslator func(string, string) (arialog.Log[[]json.RawMessage], error)
		var catalog form.Snapshot
		if backend != nil {
			openTranslator = backend.OpenTranslator
			if b, ok := backend.(interface{ ModelsForm() (*store.Form, error) }); ok {
				if f, err := b.ModelsForm(); err == nil {
					catalog, _ = f.Snapshot()
				}
			}
		}
		p, err := reg.Build(providerPkg.BuildContext{
			Loaded:         loaded,
			Knobs:          knobs,
			Resolver:       resolver,
			Templates:      formTmpls,
			OpenTranslator: openTranslator,
			Models:         catalog,
			OpenPresent:    openPresentForm,
		})
		if err != nil {
			return nil, err
		}
		return p, nil
	}
}

// registerOnAppend translates an entry when it lands; a provider without
// EntryEncoder is left to catch-up.
func registerOnAppend(backend store.Backend, p providerPkg.Provider) {
	if setter, ok := backend.(interface {
		SetStudyFolder(func(string, arialog.Log[message.Message], arialog.Entry[message.Message]) error)
	}); ok {
		if fb, ok := backend.(formdelta.Backend); ok {
			setter.SetStudyFolder(func(aria string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
				return formdelta.RecordDelivered(fb, aria, log, e)
			})
		}
	}
	setter, ok := backend.(interface {
		AddTranslatorEncoders(...store.TranslatorEncoder)
	})
	if !ok {
		return
	}
	enc, ok := p.(providerPkg.EntryEncoder)
	if !ok || enc.TranslatorChannel() == "" {
		return
	}
	setter.AddTranslatorEncoders(providerPkg.NewOnAppend(
		enc.TranslatorChannel(),
		enc.EncodeMessage,
		enc.Fingerprint,
		func(aria string) providerPkg.Form { return figaro.BoundFormAccessorFor(backend, aria) },
		func(aria string) map[string]providerPkg.Form { return figaro.StudyAccessorsFor(backend, aria) },
		func(aria string) (arialog.Log[[]json.RawMessage], error) {
			return backend.OpenTranslator(aria, enc.TranslatorChannel())
		},
	))
}

func Run() {
	stops := catchStops()
	mark.Init("angelus")
	mark.Mark("boot.begin")
	progress.Enter("loading config")
	sd := tellManager(sdnotify.TakeEnv(), startSample, startExtend)
	sockets, err := activation.TakeEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "angelus: %v\n", err)
		os.Exit(1)
	}
	hushGate := boot.TakeHushGate()
	boot.PromptPassphrase = nil
	if err := boot.MissingConfigDir(os.Getenv); err != nil {
		failStart(sockets, 1, err)
	}
	loaded, err := boot.LoadConfig()
	if err != nil {
		failStart(sockets, 1, err)
	}
	runtimeDir := boot.AngelusRuntimeDir()

	progress.Enter("waiting for the store lock")

	// Lock before the backend opens or the socket binds, so a losing daemon
	// never opens the store or steals the socket.
	lockF, err := lockStore(context.Background(), incumbentAnswersOn(sockets), sd.lockWaitStatus())
	if errors.Is(err, errStoreHeld) {
		if code := sd.storeHeldExit(); code != 0 {
			failStart(sockets, code, err)
		}
		slog.Info("another angelus already owns this store; exiting")
		os.Exit(0)
	}
	if err != nil {
		failStart(sockets, 1, err)
	}
	defer lockF.Close()

	figOtel.SetConfiguredLevel(loaded.TelemetryLevel())
	if loaded.PoolDaemon() && figOtel.LogsAtDebug() {
		failStart(sockets, 1, errors.New("FIGARO_LOG_LEVEL asks for debug logs, which carry prompt text; a daemon that leases workers does not start at that level"))
	}
	figOtel.SetOTLPEndpoint(loaded.TelemetryOTLPEndpoint())
	figOtel.SetServiceVersion(boot.ServiceVersion())
	figOtel.SetDaemon()
	otelShutdown, err := figOtel.Init(context.Background(), loaded.TelemetryDir(boot.StateDir()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: otel init: %s\n", err)
	} else {
		defer otelShutdown(context.Background())
	}
	applyDaemonPath(loaded.AngelusPath())

	applyStoreSettings(loaded)
	prepareStore(stops, sockets, loaded)

	progress.Enter("opening the store")
	backend, err := ariaBackend(loaded)
	if err != nil {
		failStart(sockets, 1, fmt.Errorf("aria backend: %w", err))
	}

	armMemoryLimit(loaded)
	applyCacheSettings(loaded, backend)

	cliEndpoint, err := cliListener(sockets)
	if err != nil {
		failStart(sockets, 1, err)
	}

	a := angelus.New(angelus.Config{
		Listener:        cliEndpoint,
		RuntimeDir:      runtimeDir,
		PprofDir:        boot.StateDir(),
		SpoolDir:        filepath.Join(boot.StateDir(), "spool"),
		SuccessionsPath: angelus.SuccessionsPath(boot.StateDir()),
		Backend:         backend,
		Settings:        loaded,
	})
	a.Build = boot.BuildRevision()
	a.Release = boot.BuildRelease()
	a.OnReady = func() { sd.serving(a.AnswersStatus) }
	if err := a.Spool.Prepare(); err != nil {
		slog.Error("spool: queued prompts from before this start may not be redelivered", "err", err)
	}
	if err := admitLocal(a, loaded.Config.Authz); err != nil {
		failStart(sockets, 1, err)
	}
	if loaded.Config.Authz.ChecksPeers() {
		tc := loaded.Config.Tools.Cgroup
		lim := toolcgroup.Limits{ParentCPUMax: tc.ParentCPUMax, ParentMemoryHigh: tc.ParentMemoryHigh,
			ToolCPUMax: tc.ToolCPUMax, ToolCPUWeight: tc.ToolCPUWeight, DaemonCPUWeight: tc.DaemonCPUWeight}
		if err := lim.Check(); err != nil {
			failStart(sockets, 1, err)
		}
		reg := toolcgroup.NewRegistry()
		a.Peercred.AttributeTools(reg)
		tools := toolcgroup.Own(reg, lim)
		if lim.Parented() {
			_, _ = tools.Root()
		}
		a.Sessions.Tools = peerChecked{tools}
		a.ToolCgroups = reg
		a.LearnLocalTools(context.Background(), loaded)
	}
	a.Policies = authz.NewPolicies(a.Owner, angelus.StoreFacts(backend))
	a.Policies.SetPoolDaemon(loaded.PoolDaemon())
	a.Policies.SetBoxes(loaded.BoxesWithEndpoints())
	a.Policies.SetBoxesRequiringClaim(loaded.BoxesRequiringClaim())
	a.Policies.SetEnforcement(authz.EnforcementOf(loaded.Config.Authz))
	a.Policies.SetIssuerScopes(authz.IssuerScopes(loaded.Config.Authz))
	if a.Issuers, err = newIssuers(loaded.Config.Authz, boot.StateDir()); err != nil {
		failStart(sockets, 1, err)
	}
	if a.APIKeys, err = newAPIKeys(loaded, backend.NodeID()); err != nil {
		failStart(sockets, 1, err)
	}
	if a.Delegations, err = authz.DelegationsFor(loaded.Config.Authz, a.Owner); err != nil {
		failStart(sockets, 1, err)
	}
	if err := a.Policies.Reload(loaded.PolicyPath()); err != nil {
		if loaded.PoolDaemon() {
			failStart(sockets, 1, fmt.Errorf("%w; a daemon that leases workers does not start without its policy", err))
		}
		slog.Error("authz: no policy in force; every call that needs one is refused", "err", err)
		fmt.Fprintf(os.Stderr, "angelus: %v; every call that needs a policy is refused until it loads\n", err)
	}
	if loaded.PoolDaemon() {
		if a.Workers, err = angelus.OpenWorkerPools(filepath.Join(boot.StateDir(), "worker-pool"), loaded); err != nil {
			failStart(sockets, 1, fmt.Errorf("%w; a daemon that leases workers does not start without its ledger", err))
		}
		a.Policies.SetLeases(a.Workers)
		a.Workers.Caller = func(pool config.PoolConfig) (workerpool.Caller, error) {
			up, err := relay.Resolve(loaded, pool.Provider)
			if err != nil {
				return nil, err
			}
			api, err := workerpool.LeaseAPI(pool.Rou2URL, up.Base())
			if err != nil {
				return nil, err
			}
			return workerpool.Rou2{Base: api, Bearer: up.Credential()}, nil
		}
	}
	figOtel.SetMemProbe(func() figOtel.MemSample {
		st := a.MemStatus()
		return figOtel.MemSample{HeapInuse: int64(st.HeapInuseBytes), HeapReleased: int64(st.HeapReleasedBytes),
			ResidentArias: st.ResidentArias, Goroutines: st.Goroutines,
			LiveFigaros: st.LiveArias, NumGC: st.NumGC, GCPauseTotalNs: st.GCPauseTotalNs}
	})

	formTmpls := boot.BuildFormTemplates()

	ctx := a.ServingContext(context.Background())
	stopRequested := make(chan struct{})
	a.StopSelf = stops.ask
	stops.arm(armedStop{
		drain: func() {
			sd.stopping()
			close(stopRequested)
		},
		cut:   a.CutDrain,
		bound: angelus.StopBound(angelus.DrainBudget),
		overdue: func() {
			slog.Error("angelus stop overran its bound, exiting with turns unsealed", "bound", angelus.StopBound(angelus.DrainBudget).String())
			removeOwnSocket(a)
			os.Exit(0)
		},
	})
	boot.OnHush(claimThenKeepHushAlive(ctx, keepHushAlive))

	decider, err := buildDecider(loaded)
	if err != nil {
		slog.Warn("decide: no decision model", "err", err)
	}

	build := buildProvider(loaded, formTmpls, backend)
	a.Models = modelcat.New(modelcat.Config{
		Build:     func(name string) (providerPkg.Provider, error) { return build(name, providerPkg.Knobs{}) },
		Providers: func() []string { return catalogProviders(loaded) },
		Known:     func(name string) bool { reg := providerPkg.Lookup(name); return reg != nil && reg.IsConfigured(loaded) },
		Interval:  loaded.CatalogRefresh,
		Form:      modelsForm(backend),
		Plans:     planUsageForm(backend),
	})
	a.Models.Form().OnCommit(func(store.Commit) { go a.PublishModelFacts() })
	a.Go("model catalog", func() { a.Models.Run(ctx) })
	warmRoutes(ctx, a, build, catalogProviders(loaded), warmStopBudget, time.After)

	if err := federate(ctx, a, loaded); err != nil {
		slog.Error("angelus peers", "err", err)
		failStart(sockets, 1, err)
	}
	handlers := angelus.NewHandlers(angelus.ServerConfig{
		Angelus:            a,
		Config:             loaded,
		ProviderFactory:    buildProviderFactory(loaded, formTmpls, backend),
		AvailableProviders: providerPkg.Names(),
		Ctx:                ctx,
		FormTemplates:      formTmpls,
		Decider:            decider,
	})
	a.Handlers = handlers.Map
	a.RemoveAria = handlers.RemoveAria
	a.RemoveAriaIf = handlers.RemoveAriaIf
	a.PurgeAriaIf = handlers.PurgeAriaIf
	handlers.RecoverSuccessions()
	if loaded.PoolDaemon() {
		handlers.RecoverWorkerPools(ctx)
		go handlers.KeepReleasingWorkers(ctx)
	}

	handlers.ResumePendingStudies()

	progress.Enter("opening the endpoints")
	if !hushGate.Await() {
		slog.Error("angelus exiting", "err", boot.ErrHushGateShut)
		failStart(sockets, 1, fmt.Errorf("%w; exiting", boot.ErrHushGateShut))
	}
	if err := serveWebEndpoint(ctx, a, loaded, sockets); err != nil {
		slog.Error("angelus web endpoint", "err", err)
		failStart(sockets, 1, err)
	}
	if err := a.OpenBoxEndpoints(ctx, loaded); err != nil {
		slog.Error("angelus box endpoint", "err", err)
		failStart(sockets, 1, err)
	}
	if err := serveNodeEndpoint(ctx, a, loaded, sockets); err != nil {
		slog.Error("angelus node endpoint", "err", err)
		failStart(sockets, 1, err)
	}
	for _, name := range sockets.Names() {
		slog.Warn("socket activation passed a socket no endpoint here serves", "name", name)
	}
	_ = sockets.Close()

	handlers.LoadNav()
	angelus.RestoreBindings(a.Registry, a.BindingsPath(), handlers.RequireAria)
	go angelus.PersistBindings(a.Registry, a.BindingsPath())
	a.Go("nav persistence", func() { handlers.PersistNav(ctx.Done()) })
	a.Go("spool redelivery", func() { handlers.Redeliver(ctx) })
	a.Go("arias.prev prune", func() { pruneAfterReady(ctx, a.Ready()) })

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-stopRequested
		slog.Info("angelus asked to stop, draining figaros", "budget", angelus.DrainBudget.String())
		a.Shutdown(angelus.DrainBudget)
	}()

	err = a.Run(ctx)
	select {
	case <-stopRequested:
		<-drained
	default:
	}
	removeOwnSocket(a)
	if err != nil {
		slog.Error("angelus run", "err", err)
		fmt.Fprintf(os.Stderr, "angelus: %v\n", err)
		os.Exit(1)
	}
}

func removeOwnSocket(a *angelus.Angelus) {
	if !a.InheritedSocket() {
		os.Remove(a.SocketPath)
	}
}

func cliListener(sockets *activation.Sockets) (net.Listener, error) {
	if !sockets.Active() {
		return nil, nil
	}
	ln, ok, err := sockets.Listener(cliSocketName)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("socket activation passed %q and no socket named %q: give the CLI endpoint's socket FileDescriptorName=%s",
			sockets.Names(), cliSocketName, cliSocketName)
	}
	return ln, nil
}

const (
	cliSocketName  = "angelus"
	webSocketName  = "web"
	nodeSocketName = "node"
)

func endpointListener(sockets *activation.Sockets, name string, bind func() (net.Listener, error)) (ln net.Listener, inherited bool, err error) {
	if ln, ok, err := sockets.Listener(name); ok || err != nil {
		return ln, ok, err
	}
	ln, err = bind()
	return ln, false, err
}

func serveWebEndpoint(ctx context.Context, a *angelus.Angelus, loaded *config.Loaded, sockets *activation.Sockets) error {
	web, ok, err := loaded.WebEndpoint()
	if err != nil || !ok {
		return err
	}
	ln, inherited, err := endpointListener(sockets, webSocketName, func() (net.Listener, error) { return angelus.ListenUnix(web.Path, web.Mode) })
	if err != nil {
		return fmt.Errorf("endpoint.web: %w", err)
	}
	admit, err := webAuthenticator(web.Authn, web.Path, a.SocketPath, loaded.Config.Authz, authz.Bearers{Issuers: a.Issuers, Keys: a.APIKeys, Delegations: a.Delegations})
	if err != nil {
		ln.Close()
		return fmt.Errorf("endpoint.web: %w", err)
	}
	endpoint, err := webEndpointLimits(loaded, web, admit)
	if err != nil {
		ln.Close()
		return err
	}
	slog.Info("web endpoint listening", "path", web.Path, "inherited", inherited, "authn", web.Authn, "max_conn_age", web.MaxConnAge.String(), "edge_follow_max_age", endpoint.FollowMaxAge.String(), "admits", admit != nil)
	a.Go("web endpoint socket", func() {
		if !inherited {
			defer os.Remove(web.Path)
		}
		if err := a.ServeWeb(ctx, ln, endpoint); err != nil {
			slog.Error("web endpoint", "err", err)
		}
	})
	return nil
}

func webEndpointLimits(loaded *config.Loaded, web config.WebEndpoint, admit angelus.WebAdmit) (angelus.Web, error) {
	endpoint := angelus.Web{Admit: admit, MaxConnAge: web.MaxConnAge}
	if web.Authn != "upstream" {
		return endpoint, nil
	}
	var err error
	endpoint.FollowMaxAge, err = loaded.EdgeFollowMaxAge()
	return endpoint, err
}

func admitLocal(a *angelus.Angelus, cfg config.AuthzConfig) error {
	peer, err := authz.NewPeercred(uint32(os.Getuid()), cfg.Peercred)
	if err != nil {
		return err
	}
	owner, err := authz.OwnerOf(cfg, peer.Self())
	if err != nil {
		return err
	}
	a.Peercred, a.Owner = peer, owner
	return nil
}

func webAuthenticator(name, listen, cliEndpoint string, cfg config.AuthzConfig, b authz.Bearers) (angelus.WebAdmit, error) {
	if len(cfg.Issuers) == 0 {
		b.Issuers = nil
	}
	switch name {
	case "upstream":
		u, err := authz.NewUpstream(cfg.Upstream, listen, cliEndpoint, b.Issuers)
		if err != nil {
			return nil, err
		}
		return u.AdmitRequest, nil
	case "bearer":
		if b.Issuers == nil && b.Keys == nil {
			return nil, fmt.Errorf("authn = \"bearer\" needs [[authz.issuers]] or a [troupe] whose api keys it takes")
		}
		return b.AdmitRequest, nil
	}
	return nil, fmt.Errorf("authn %q: want \"upstream\" or \"bearer\"", name)
}

const warmStopBudget = 4 * time.Second

func warmRoutes(ctx context.Context, a *angelus.Angelus, build angelus.ProviderFactory, names []string, stopBudget time.Duration, after func(time.Duration) <-chan time.Time) {
	built := make(chan struct{})
	go func() {
		defer close(built)
		for _, name := range names {
			if ctx.Err() != nil {
				return
			}
			p, err := build(name, providerPkg.Knobs{})
			if err != nil {
				continue
			}
			if w, ok := p.(interface{ Warm() }); ok {
				w.Warm()
			}
		}
	}()
	a.Go("route warm", func() { awaitWarmWithinStopBudget(ctx, built, stopBudget, after) })
}

func awaitWarmWithinStopBudget(ctx context.Context, built <-chan struct{}, budget time.Duration, after func(time.Duration) <-chan time.Time) {
	select {
	case <-built:
		return
	case <-ctx.Done():
	}
	select {
	case <-built:
	case <-after(budget):
		slog.Warn("route warm: a provider build outlasted the stop budget; the stop no longer waits for it", "budget", budget.String())
	}
}

func catalogProviders(loaded *config.Loaded) []string {
	if names := loaded.ListProviders(); len(names) > 0 {
		out := make([]string, 0, len(names))
		for _, name := range names {
			if reg := providerPkg.Lookup(name); reg != nil && reg.IsConfigured(loaded) {
				out = append(out, name)
			}
		}
		return out
	}
	return providerPkg.ConfiguredNames(loaded)
}

type peerChecked struct{ *toolcgroup.Tree }

func (p peerChecked) FD(figaro string) (int, error) {
	fd, err := p.Tree.FD(figaro)
	if err != nil {
		return fd, fmt.Errorf("%w; [authz] peer_check = false runs tools unattributed", err)
	}
	return fd, nil
}

func openPresentForm() providerPkg.PresentForm { return store.NewPresentForm() }
