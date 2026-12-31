package angelus

import (
	"context"
	"errors"
	"fmt"
	"github.com/jack-work/figaro/internal/config"
	"strings"
	"time"

	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/jkauthz"
	"github.com/jack-work/jkrpc"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/tool"
)

func (a *Angelus) SweepLifetimesNow() {
	if s, ok := a.Backend.(roleSeeder); ok {
		if _, ready := a.roles(); !ready {
			s.SeedRoles(context.Background(), 0)
		}
	}
	a.expireTTL()
	r := a.reclaims()
	r.drain(context.Background())
	deadline := time.Now().Add(10 * time.Second)
	for !r.quiet() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
}

func SetMaxEndpointFrameForTest(t interface{ Cleanup(func()) }, n int) {
	old := maxEndpointFrame
	maxEndpointFrame = n
	t.Cleanup(func() { maxEndpointFrame = old })
}

func (a *Angelus) ExpireTTLForBench() { a.expireTTL() }

func (hs *Handlers) AfterKillCheckForTest(fn func()) { hs.h.afterKillCheck = fn }

func (a *Angelus) WaitReclaimsForBench() {
	r := a.reclaims()
	r.drain(context.Background())
	for !r.quiet() {
		time.Sleep(100 * time.Microsecond)
	}
}

func (a *Angelus) WaitPacedReclaimsForBench() {
	r := a.reclaims()
	for !r.quiet() {
		time.Sleep(time.Millisecond)
	}
}

func (a *Angelus) RetainFormsForBench(ctx context.Context) { a.retainForms(ctx, false) }

func (a *Angelus) SetReclaimBatchForBench(n int) { a.reclaims().batch = n }

func FormViewForTest(id string) *rpc.FormView { return formViewOf(id) }

func (a *Angelus) SeedRolesNow() {
	if s, ok := a.Backend.(roleSeeder); ok {
		if _, ready := a.roles(); !ready {
			s.SeedRoles(context.Background(), 0)
		}
	}
}

func (hs *Handlers) OnGCReap(hook func(stage, id string)) { hs.h.gcReapHook = hook }

func (hs *Handlers) RefuseSuccessionCastsForTest(fn func(role string) error) {
	hs.h.successionCastHook = fn
}

func (hs *Handlers) SweepSuccessionsAt(now time.Time) {
	hs.h.succ.now = func() time.Time { return now }
	hs.h.sweepSuccessions()
	hs.h.succ.now = time.Now
}

func (hs *Handlers) SuccessionPhase(old string) string {
	if r := hs.h.succ.of(old); r != nil {
		return r.Phase
	}
	return ""
}

func (hs *Handlers) SuccessorOf(old string) string {
	if r := hs.h.succ.of(old); r != nil {
		return r.Successor
	}
	return ""
}

func (hs *Handlers) HoldSuccessionsForTest() (letGo func()) {
	hs.h.succ.run.Lock()
	return hs.h.succ.run.Unlock
}

func (hs *Handlers) EndTurnForTest(e figaro.TurnEnd) {
	hs.h.succ.load()
	hs.h.advanceSuccession(e)
}

func (hs *Handlers) EndTurnAtForTest(now time.Time, e figaro.TurnEnd) {
	hs.h.succ.now = func() time.Time { return now }
	hs.EndTurnForTest(e)
	hs.h.succ.now = time.Now
}

func (hs *Handlers) KeepAsleepForTest(id string) (letGo func()) {
	_ = hs.h.angelus.Registry.Kill(id)
	set := func(on bool) {
		hs.h.restoreMu.Lock()
		defer hs.h.restoreMu.Unlock()
		if hs.h.releasing == nil {
			hs.h.releasing = map[string]bool{}
		}
		hs.h.releasing[id] = on
	}
	set(true)
	return func() { set(false) }
}

func (hs *Handlers) WaitSuccessionsForTest() {
	hs.h.succ.run.Lock()
	defer hs.h.succ.run.Unlock()
}

func (a *Angelus) SetJoinBoundForTest(d time.Duration) { a.joinFor = d }

func (a *Angelus) StoppingForTest() bool { return a.inflight.sealed.Load() }

func (a *Angelus) OutForTest() []string {
	a.inflight.mu.Lock()
	defer a.inflight.mu.Unlock()
	return a.inflight.names()
}

var ErrStoppingForTest = errStopping

func (a *Angelus) JoinedForTest(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	return a.refusingWhenStopping(method, a.joined(method, next))
}

func (a *Angelus) CloseEndpointsUnusedSince(when time.Time) { a.closeEndpointsUnusedSince(when) }

func (a *Angelus) EndpointsForTest() []string { return a.Hubs.ids() }

func (a *Angelus) LeaveHubForTest(id string) { a.Hubs.putIfAbsent(id, newAriaHub(id)) }

func (hs *Handlers) PoolOutfitHash(pool string) (string, error) {
	p, err := hs.h.poolOutfit(pool)
	return p.hash, err
}

func (hs *Handlers) MintLeased(ctx context.Context, pool, key string, generation uint64) (figaro, role string, err error) {
	m, err := hs.h.mintLeased(ctx, pool, key, generation)
	return m.Figaro, m.Role, err
}

func (hs *Handlers) Place(ctx context.Context, node, under string) error {
	return hs.h.place(ctx, node, under)
}

func (hs *Handlers) PoolNode(pool string) (string, bool) {
	return poolNodeOf(hs.h.angelus.Backend, pool)
}

func (s *WorkerPools) BeginMint(box string) (minted func(id string), done func(), err error) {
	call, err := s.beginMint(box)
	if err != nil {
		return nil, nil, err
	}
	return call.minted, call.done, nil
}

func (hs *Handlers) KeepReleasingWorkersEvery(ctx context.Context, every time.Duration) {
	hs.h.keepReleasingWorkers(ctx, every)
}

func (s *WorkerPools) ForgetLease(box string) { s.forgetLease(box) }

func (hs *Handlers) ProviderIn(box, name string) (provider.Provider, error) {
	return hs.h.boxedFactory()(name, provider.Knobs{Sandbox: box})
}

func (hs *Handlers) ToolsAtWake(box, figaroID string) []string {
	return hs.h.toolsIn(box, figaroID, func() *tool.Registry {
		r := tool.NewRegistry()
		r.MustRegister(&tool.ReadTool{}, &tool.WriteTool{})
		return r
	}).Names()
}

func (hs *Handlers) RunToolAtWake(ctx context.Context, box, figaroID, name string, args map[string]any) (string, error) {
	t, ok := hs.h.toolsIn(box, figaroID, tool.NewRegistry).Get(name)
	if !ok {
		return "", fmt.Errorf("no tool %s at wake in %s", name, box)
	}
	out, err := t.Execute(ctx, args, nil)
	var text strings.Builder
	for _, c := range out {
		text.WriteString(c.Text)
	}
	return text.String(), err
}

func (hs *Handlers) SayAs(ctx context.Context, box, figaroID, text string) error {
	return hs.h.sayAs(ctx, box, figaroID, text)
}

func AsLeasedBox(box string) context.Context {
	return authz.WithSubject(inProcess(context.Background()), jkauthz.Subject{Principal: authz.BoxPrincipal(box)})
}

func AsLeasedBoxThrough(box string, endpoint authz.Endpoint) context.Context {
	return authz.WithSubject(authz.WithEndpoint(context.Background(), endpoint), jkauthz.Subject{Principal: authz.BoxPrincipal(box)})
}

func (hs *Handlers) ImportStateForTest(ctx context.Context, node, token string) (rpc.ImportState, error) {
	return hs.h.importState(ctx, node, token, true)
}

func (hs *Handlers) MovingForTest(id string) bool {
	_, ok := hs.h.moving.of(id)
	return ok
}

func (a *Angelus) liveChildrenOf(id string) []string {
	var out []string
	for _, kid := range a.topology().Children(id) {
		if a.isLiveAria(kid) {
			out = append(out, kid)
		}
	}
	return out
}

func (hs *Handlers) FanoutDriftForTest() []rpc.FanoutDrift { return hs.h.angelus.fanoutDrift() }

func (hs *Handlers) KeepStoreGenerationForTest(n int) { hs.h.storeGenerationAs = n }

func (hs *Handlers) FailTellingMovedForTest() {
	hs.h.tellMovedAway = func(t formdelta.MoveTeller, _ formdelta.ResidentTeller, ids []string, _ string) (map[string][]string, error) {
		return t.StudiersOfEach(ids), errors.New("the studier could not be told")
	}
}

func (hs *Handlers) SayNoStoreGenerationForTest() { hs.h.storeGenerationAs = -1 }

func (hs *Handlers) SettleDeparturesForTest(ctx context.Context) { hs.h.settleDepartures(ctx) }

func (hs *Handlers) LetGoForTest(token string) error {
	mv, err := hs.h.mover()
	if err != nil {
		return err
	}
	dep, ok := mv.Moves().Departure(token)
	if !ok {
		return nil
	}
	return hs.h.letGo(mv, dep)
}

func (hs *Handlers) DuringTellForTest(fn func()) {
	hs.h.tellMovedAway = func(t formdelta.MoveTeller, r formdelta.ResidentTeller, ids []string, to string) (map[string][]string, error) {
		fn()
		return formdelta.TellAllMovedAway(t, r, ids, to)
	}
}

func (hs *Handlers) OwnerForTest(id string) (string, bool) { return hs.h.fed.dir.Owner(id) }

func (hs *Handlers) LearnForTest(id, node string) { hs.h.fed.dir.Learn(id, node) }

func KillsAtAVersionForTest(method string, params string) bool {
	return killsAtAVersion(method, []byte(params))
}

func (hs *Handlers) ServeLocalFromForTest(exec string) {
	hs.h.configMu.Lock()
	defer hs.h.configMu.Unlock()
	hs.h.config.Config.Sandbox.Boxes = map[string]config.BoxConfig{config.LocalSandbox: {Exec: exec}}
}
