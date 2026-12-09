package modelcat

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

type fakeProvider struct {
	mu    sync.Mutex
	list  []provider.ModelInfo
	err   error
	gate  chan struct{}
	calls *atomic.Int32
}

func (p *fakeProvider) fail(err error) {
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
}

func (c *Catalog) inflight(providerName string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.provs[providerName]
	return st != nil && st.inflight
}

func (p *fakeProvider) Name() string        { return "fake" }
func (p *fakeProvider) Fingerprint() string { return "fake/v1" }
func (p *fakeProvider) SetModel(string)     {}
func (p *fakeProvider) Send(context.Context, provider.SendInput, provider.Bus) error {
	return errors.New("not a sender")
}
func (p *fakeProvider) Models(ctx context.Context) ([]provider.ModelInfo, error) {
	p.calls.Add(1)
	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.list, p.err
}

type tableProvider struct {
	*fakeProvider
	table map[string]int
}

func (p *tableProvider) SeedModel(model string) (models.Entry, bool) {
	w, ok := p.table[model]
	e := models.Entry{Context: models.Context{Default: w}}
	e.Mark("context", models.SourceMapping)
	return e, ok
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newClock() *clock { return &clock{now: time.UnixMilli(1_760_000_000_000)} }

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, time.Minute, 2*time.Millisecond)
}

func limitOf(c *Catalog, providerName, model string) int {
	return models.EntryLimit(c.Snapshot(), providerName, model, "")
}

// A miss returns at once and the fill arrives as a commit: nothing that reads
// the catalog may wait on a provider's network.
func TestWantNeverBlocksAndFillsFromTheListing(t *testing.T) {
	var calls atomic.Int32
	gate := make(chan struct{})
	fp := &fakeProvider{calls: &calls, gate: gate, list: []provider.ModelInfo{
		{ID: "m1", Entry: models.Entry{Name: "Model One", Context: models.Context{Default: 200_000, Long: 1_000_000}, MaxOutput: 64_000}},
		{ID: "m2", Entry: models.Entry{Context: models.Context{Default: 128_000}}},
	}}
	clk := newClock()
	c := New(Config{Build: func(string) (provider.Provider, error) { return fp, nil }, Now: clk.Now})

	var commits atomic.Int32
	c.Form().OnCommit(func(store.Commit) { commits.Add(1) })

	done := make(chan struct{})
	go func() { c.Want("gw", "m1"); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Want blocked on a provider that has not answered")
	}
	require.Equal(t, 0, limitOf(c, "gw", "m1"))

	close(gate)
	waitFor(t, func() bool { return limitOf(c, "gw", "m1") == 200_000 })

	e, ok := models.Lookup(c.Snapshot(), "gw", "m1")
	require.True(t, ok)
	require.Equal(t, models.Entry{Name: "Model One", Context: models.Context{Default: 200_000, Long: 1_000_000},
		MaxOutput: 64_000}, e)
	require.Equal(t, 128_000, limitOf(c, "gw", "m2"))
	st, ok := models.ProviderStatus(c.Snapshot(), "gw")
	require.True(t, ok)
	require.Equal(t, clk.Now().UnixMilli(), st.RefreshedAt.UnixMilli())
	require.Empty(t, st.Error)
	require.Equal(t, int32(1), calls.Load())
	require.Positive(t, commits.Load())
}

// The table lands before the listing answers, so an alias the endpoint never
// lists has a capacity in milliseconds, and keeps it through the refresh.
func TestTableSeedsAWantedAliasBeforeTheNetworkAnswers(t *testing.T) {
	var calls atomic.Int32
	gate := make(chan struct{})
	tp := &tableProvider{
		fakeProvider: &fakeProvider{calls: &calls, gate: gate, list: []provider.ModelInfo{{ID: "claude-x-20260101", Entry: models.Entry{Context: models.Context{Default: 400_000}}}}},
		table:        map[string]int{"claude-x": 1_000_000},
	}
	c := New(Config{Build: func(string) (provider.Provider, error) { return tp, nil }, Now: newClock().Now})

	c.Want("anthropic", "claude-x")
	waitFor(t, func() bool { return limitOf(c, "anthropic", "claude-x") == 1_000_000 })
	waitFor(t, func() bool { return calls.Load() == 1 })

	close(gate)
	waitFor(t, func() bool { return limitOf(c, "anthropic", "claude-x-20260101") == 400_000 })
	e, ok := models.Lookup(c.Snapshot(), "anthropic", "claude-x")
	require.True(t, ok, "a successful listing must not drop the table's alias")
	require.Equal(t, models.SourceMapping, e.Source("context"))
}

// A failing provider is not hammered: one attempt per retry window, its error
// on the record, and whatever it knew before kept.
func TestFailureIsRecordedAndRetriedOnlyAfterTheWindow(t *testing.T) {
	var calls, builds atomic.Int32
	fp := &fakeProvider{calls: &calls, list: []provider.ModelInfo{{ID: "m", Entry: models.Entry{Context: models.Context{Default: 100}}}}}
	clk := newClock()
	c := New(Config{
		Build: func(string) (provider.Provider, error) { builds.Add(1); return fp, nil },
		Now:   clk.Now, Interval: fixedInterval(time.Hour), Retry: 10 * time.Minute,
	})

	c.Want("p", "m")
	waitFor(t, func() bool { return limitOf(c, "p", "m") == 100 })
	waitFor(t, func() bool { return !c.inflight("p") })

	fp.fail(errors.New("401 unauthorized"))
	clk.advance(2 * time.Hour)
	c.Want("p", "m")
	waitFor(t, func() bool {
		st, _ := models.ProviderStatus(c.Snapshot(), "p")
		return st.Error == "401 unauthorized"
	})
	require.Equal(t, 100, limitOf(c, "p", "m"), "a failed refresh keeps the last good entry")

	waitFor(t, func() bool { return !c.inflight("p") })
	listings, before := calls.Load(), builds.Load()
	for i := 0; i < 5; i++ {
		c.Want("p", "m")
		c.Want("p", "unknown")
	}
	waitFor(t, func() bool { return !c.inflight("p") })
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, listings, calls.Load(), "inside the retry window the provider is not listed again")
	require.Equal(t, before+1, builds.Load(), "a new id costs one table pass, and asking again costs nothing")

	fp.fail(nil)
	clk.advance(11 * time.Minute)
	c.Want("p", "m")
	waitFor(t, func() bool {
		st, _ := models.ProviderStatus(c.Snapshot(), "p")
		return st.Error == "" && calls.Load() == listings+1
	})
}

// A Want that lands while a listing is still committing does nothing: it is
// not a second listing and it is not remembered. The next Want after the
// listing ends is the one that is served.
func TestAWantWhileTheListingCommitsDoesNothingAndTheNextWantIsServed(t *testing.T) {
	var calls atomic.Int32
	fp := &fakeProvider{calls: &calls, list: []provider.ModelInfo{{ID: "m", Entry: models.Entry{Context: models.Context{Default: 100}}}}}
	clk := newClock()
	c := New(Config{
		Build: func(string) (provider.Provider, error) { return fp, nil },
		Now:   clk.Now, Interval: fixedInterval(time.Hour), Retry: 10 * time.Minute,
	})
	hold := make(chan struct{})
	c.Form().OnCommit(func(store.Commit) { <-hold })
	released := false
	release := func() {
		if !released {
			released = true
			close(hold)
		}
	}
	defer release()

	c.Want("p", "m")
	waitFor(t, func() bool { return limitOf(c, "p", "m") == 100 })

	fp.fail(errors.New("401 unauthorized"))
	clk.advance(2 * time.Hour)
	c.Want("p", "m")
	require.Equal(t, int32(1), calls.Load(), "a Want during the commit is not a second listing")

	release()
	waitFor(t, func() bool { return !c.inflight("p") })
	c.Want("p", "m")
	waitFor(t, func() bool {
		st, _ := models.ProviderStatus(c.Snapshot(), "p")
		return st.Error == "401 unauthorized"
	})
}

// A listing that just succeeded must not make an alias it never names wait out
// the retry window: the table answers it now, and nothing is listed again.
func TestAnUnlistedAliasAfterAFreshListingIsSeededAtOnce(t *testing.T) {
	var calls atomic.Int32
	tp := &tableProvider{
		fakeProvider: &fakeProvider{calls: &calls, list: []provider.ModelInfo{{ID: "claude-x-20260101", Entry: models.Entry{Context: models.Context{Default: 400_000}}}}},
		table:        map[string]int{"claude-old": 200_000},
	}
	c := New(Config{Build: func(string) (provider.Provider, error) { return tp, nil }, Now: newClock().Now})
	c.Want("anthropic", "claude-x-20260101")
	waitFor(t, func() bool { return limitOf(c, "anthropic", "claude-x-20260101") == 400_000 })
	waitFor(t, func() bool { return !c.inflight("anthropic") })

	c.Want("anthropic", "claude-old")
	waitFor(t, func() bool { return limitOf(c, "anthropic", "claude-old") == 200_000 })
	require.Equal(t, int32(1), calls.Load())
}

func TestFreshEntriesAreNotRefetched(t *testing.T) {
	var calls atomic.Int32
	fp := &fakeProvider{calls: &calls, list: []provider.ModelInfo{{ID: "m", Entry: models.Entry{Context: models.Context{Default: 100}}}}}
	clk := newClock()
	c := New(Config{Build: func(string) (provider.Provider, error) { return fp, nil }, Now: clk.Now, Interval: fixedInterval(time.Hour)})

	c.Want("p", "m")
	waitFor(t, func() bool { return limitOf(c, "p", "m") == 100 })
	waitFor(t, func() bool { return !c.inflight("p") })

	for i := 0; i < 10; i++ {
		c.Want("p", "m")
	}
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, int32(1), calls.Load())

	clk.advance(2 * time.Hour)
	c.Want("p", "m")
	waitFor(t, func() bool { return calls.Load() == 2 })
}

// An unchanged refresh moves one key, the refresh stamp; it must not rewrite
// every entry and wake every client for nothing.
func TestAnUnchangedRefreshTouchesOnlyTheStamp(t *testing.T) {
	var calls atomic.Int32
	fp := &fakeProvider{calls: &calls, list: []provider.ModelInfo{{ID: "a", Entry: models.Entry{Context: models.Context{Default: 1}}}, {ID: "b", Entry: models.Entry{Context: models.Context{Default: 2}}}}}
	clk := newClock()
	c := New(Config{Build: func(string) (provider.Provider, error) { return fp, nil }, Now: clk.Now, Interval: fixedInterval(time.Hour)})
	c.Want("p", "a")
	waitFor(t, func() bool { return limitOf(c, "p", "b") == 2 })
	waitFor(t, func() bool { return !c.inflight("p") })

	var mu sync.Mutex
	var patches []form.Patch
	c.Form().OnCommit(func(cm store.Commit) { mu.Lock(); patches = append(patches, cm.Patch); mu.Unlock() })
	clk.advance(2 * time.Hour)
	c.Want("p", "a")
	waitFor(t, func() bool { return calls.Load() == 2 && !c.inflight("p") })

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, patches, 1)
	var keys []string
	for _, e := range patches[0].Entries() {
		keys = append(keys, e.Key)
	}
	sort.Strings(keys)
	require.Equal(t, []string{"p.attempted_at", "p.refreshed_at"}, keys)
}

// plan_usage carries a fetched_at the provider restamps on every listing. A
// listing whose usage differs only in that stamp changes nothing a reader
// shows, so it must not reach the form.
func TestARefreshThatMovesOnlyFetchedAtCommitsNothingOnPlanUsage(t *testing.T) {
	var calls atomic.Int32
	used := 40.0
	listing := func(at time.Time) []provider.ModelInfo {
		return []provider.ModelInfo{{ID: "a", Entry: models.Entry{PlanUsage: &models.PlanUsage{Plan: "max",
			Windows: []models.PlanWindow{{Window: "five_hour", UsedPercent: &used, FetchedAt: at}}}}}}
	}
	clk := newClock()
	fp := &fakeProvider{calls: &calls, list: listing(clk.Now())}
	c := New(Config{Build: func(string) (provider.Provider, error) { return fp, nil }, Now: clk.Now, Interval: fixedInterval(time.Hour)})
	c.Want("p", "a")
	waitFor(t, func() bool { return calls.Load() == 1 && !c.inflight("p") })
	require.NotNil(t, models.PlanUsageIn(c.PlanUsage(), "p", "a"), "the usage landed on @plan-usage")
	_, onModels := c.Snapshot().Get(models.EntryKey("p", "a") + ".plan_usage")
	require.False(t, onModels, "@models carries no plan usage")

	var mu sync.Mutex
	var keys []string
	c.PlanUsageForm().OnCommit(func(cm store.Commit) {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range cm.Patch.Entries() {
			keys = append(keys, e.Key)
		}
	})
	clk.advance(2 * time.Hour)
	fp.mu.Lock()
	fp.list = listing(clk.Now())
	fp.mu.Unlock()
	c.Want("p", "a")
	waitFor(t, func() bool { return calls.Load() == 2 && !c.inflight("p") })

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, keys, "@plan-usage moved for a fetched_at alone")
}

type modelsStore struct {
	root string
	be   *store.XwalBackend
}

func openModelsStore(t *testing.T, root string) (*modelsStore, *store.Form) {
	t.Helper()
	be, err := store.NewXwalBackend(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	f, err := be.ModelsForm()
	require.NoError(t, err)
	return &modelsStore{root: root, be: be}, f
}

func (s *modelsStore) reopen(t *testing.T) *store.Form {
	t.Helper()
	require.NoError(t, s.be.Close())
	next, f := openModelsStore(t, s.root)
	*s = *next
	return f
}

func TestTheCatalogSurvivesARestart(t *testing.T) {
	root := t.TempDir()
	be, err := store.NewXwalBackend(root, 0)
	require.NoError(t, err)
	f, err := be.ModelsForm()
	require.NoError(t, err)
	var calls atomic.Int32
	fp := &fakeProvider{calls: &calls, list: []provider.ModelInfo{{ID: "gpt-4.1", Entry: models.Entry{Context: models.Context{Default: 1_047_576}}}}}
	c := New(Config{Build: func(string) (provider.Provider, error) { return fp, nil }, Form: f})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { c.Run(ctx); close(ran) }()
	c.Want("openai", "gpt-4.1")
	waitFor(t, func() bool { return limitOf(c, "openai", "gpt-4.1") == 1_047_576 })
	cancel()
	<-ran
	_, version := f.Snapshot()
	require.NoError(t, be.Close())

	_, againForm := openModelsStore(t, root)
	again := New(Config{Form: againForm})
	require.Equal(t, 1_047_576, limitOf(again, "openai", "gpt-4.1"), "a cold daemon answers from the store before any network")
	_, againVersion := again.Form().Snapshot()
	require.Equal(t, version, againVersion)
}

// The first daemon on this version finds the old cache file: it becomes the
// form's first patch, and the file goes.
func TestTheOldCacheFileIsImportedOnceAndRemoved(t *testing.T) {
	root := t.TempDir()
	old := New(Config{})
	old.publish("openai", models.Provider{IR: models.IRVersion, RefreshedAt: 7, Node: models.NewNode(map[string]models.Entry{"gpt-4.1": {Context: models.Context{Default: 1_047_576}}})})
	data, err := json.Marshal(old.Snapshot())
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "models.json")
	require.NoError(t, os.WriteFile(path, data, 0o644))

	st, f := openModelsStore(t, root)
	require.NoError(t, Import(f, path))
	_, err = os.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
	c := New(Config{Form: f})
	require.Equal(t, 1_047_576, limitOf(c, "openai", "gpt-4.1"))
	_, imported := f.Snapshot()

	f = st.reopen(t)
	snap, version := f.Snapshot()
	require.Equal(t, imported, version)
	require.Equal(t, 1_047_576, models.EntryLimit(snap, "openai", "gpt-4.1", ""))

	stale := New(Config{})
	stale.publish("openai", models.Provider{IR: models.IRVersion, RefreshedAt: 1, Node: models.NewNode(map[string]models.Entry{"gpt-4.1": {Context: models.Context{Default: 8}}})})
	data, err = json.Marshal(stale.Snapshot())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
	require.NoError(t, Import(f, path))
	_, after := f.Snapshot()
	require.Equal(t, version, after, "a form that already holds the catalog ignores a stray file")
	_, err = os.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestANilCatalogAnswersNothing(t *testing.T) {
	var c *Catalog
	c.Want("p", "m")
	require.Equal(t, 0, c.Limit("p", "m"))
	require.Equal(t, 0, c.Snapshot().Len())
}

func TestBuildFailureIsRecorded(t *testing.T) {
	c := New(Config{Build: func(string) (provider.Provider, error) { return nil, errors.New("unknown provider: \"nope\"") }, Now: newClock().Now})
	c.Want("nope", "m")
	waitFor(t, func() bool {
		st, ok := models.ProviderStatus(c.Snapshot(), "nope")
		return ok && st.Error != ""
	})
}

// Once Run has stopped, a late want must not start a refresh: it would race
// the WaitGroup the shutdown is already waiting on, and write after the save.
func TestAWantAfterShutdownStartsNothing(t *testing.T) {
	var builds atomic.Int32
	c := New(Config{Build: func(string) (provider.Provider, error) {
		builds.Add(1)
		return &fakeProvider{calls: new(atomic.Int32)}, nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { c.Run(ctx); close(ran) }()
	cancel()
	<-ran

	c.Want("p", "m")
	time.Sleep(20 * time.Millisecond)
	require.Zero(t, builds.Load())
}

func runCatalog(t *testing.T, c *Catalog) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { c.Run(ctx); close(ran) }()
	t.Cleanup(func() { cancel(); <-ran })
}

func perProvider(fps map[string]*fakeProvider) Builder {
	return func(name string) (provider.Provider, error) {
		fp, ok := fps[name]
		if !ok {
			return nil, errors.New("unknown provider: " + name)
		}
		return fp, nil
	}
}

func fixedInterval(d time.Duration) func(string) time.Duration {
	return func(string) time.Duration { return d }
}

type ticks chan chan time.Time

func (t ticks) after(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	t <- ch
	return ch
}

// The daemon lists every configured provider once its entry outlives that
// provider's interval, so a reader never waits on a provider: nobody has to want
// a model first.
func TestTheRunListsEachProviderOnItsOwnInterval(t *testing.T) {
	clk := newClock()
	a := &fakeProvider{calls: new(atomic.Int32), list: []provider.ModelInfo{{ID: "a1", Entry: models.Entry{Context: models.Context{Default: 100}}}}}
	b := &fakeProvider{calls: new(atomic.Int32), list: []provider.ModelInfo{{ID: "b1", Entry: models.Entry{Context: models.Context{Default: 200}}}}}
	every := map[string]time.Duration{"a": 2 * time.Minute, "b": time.Hour}
	tk := make(ticks)
	c := New(Config{
		Build:     perProvider(map[string]*fakeProvider{"a": a, "b": b}),
		Providers: func() []string { return []string{"a", "b"} },
		Interval:  func(name string) time.Duration { return every[name] },
		Now:       clk.Now,
		After:     tk.after,
	})
	runCatalog(t, c)
	tick := <-tk
	waitFor(t, func() bool { return limitOf(c, "a", "a1") == 100 && limitOf(c, "b", "b1") == 200 })
	require.Equal(t, int32(1), a.calls.Load())
	require.Equal(t, int32(1), b.calls.Load())

	clk.advance(time.Minute)
	tick <- clk.Now()
	tick = <-tk
	require.Equal(t, int32(1), a.calls.Load())

	clk.advance(90 * time.Second)
	tick <- clk.Now()
	<-tk
	waitFor(t, func() bool { return a.calls.Load() == 2 })
	require.Equal(t, int32(1), b.calls.Load())
}

// A restart lists only what the snapshot holds stale; a fresh provider waits for
// the poll.
func TestStartListsOnlyStaleProviders(t *testing.T) {
	clk := newClock()
	fresh := &fakeProvider{calls: new(atomic.Int32), list: []provider.ModelInfo{{ID: "f1", Entry: models.Entry{Context: models.Context{Default: 1}}}}}
	stale := &fakeProvider{calls: new(atomic.Int32), list: []provider.ModelInfo{{ID: "s1", Entry: models.Entry{Context: models.Context{Default: 1}}}}}
	st, f := openModelsStore(t, t.TempDir())
	seed := New(Config{Build: perProvider(map[string]*fakeProvider{"fresh": fresh, "stale": stale}), Form: f, Now: clk.Now})
	require.NoError(t, seed.Refresh(context.Background(), "fresh", "stale"))
	fresh.calls.Store(0)
	stale.calls.Store(0)

	clk.advance(time.Hour)
	raw := seed.current("stale")
	raw.RefreshedAt = clk.Now().Add(-7 * time.Hour).UnixMilli()
	seed.publish("stale", raw)

	c := New(Config{
		Build:     perProvider(map[string]*fakeProvider{"fresh": fresh, "stale": stale}),
		Providers: func() []string { return []string{"fresh", "stale", "never"} },
		Interval:  fixedInterval(6 * time.Hour),
		Form:      st.reopen(t),
		Now:       clk.Now,
	})
	runCatalog(t, c)
	waitFor(t, func() bool { return stale.calls.Load() == 1 })
	waitFor(t, func() bool {
		st, ok := models.ProviderStatus(c.Snapshot(), "never")
		return ok && st.Error != ""
	})
	require.Zero(t, fresh.calls.Load())
}

// Refresh waits for a listing that starts after the call: one already in flight
// may have begun before a login and would answer with the old credential.
func TestRefreshWaitsForAListingThatStartsAfterIt(t *testing.T) {
	gate := make(chan struct{})
	fp := &fakeProvider{calls: new(atomic.Int32), gate: gate, list: []provider.ModelInfo{{ID: "m", Entry: models.Entry{Context: models.Context{Default: 1}}}}}
	c := New(Config{Build: perProvider(map[string]*fakeProvider{"p": fp})})
	first := c.list("p")
	waitFor(t, func() bool { return fp.calls.Load() == 1 })

	refreshed := make(chan error, 1)
	go func() { refreshed <- c.Refresh(context.Background(), "p") }()
	gate <- struct{}{}
	<-first
	select {
	case <-refreshed:
		t.Fatal("Refresh returned on the listing that was already in flight")
	case <-time.After(20 * time.Millisecond):
	}
	gate <- struct{}{}
	require.NoError(t, <-refreshed)
	require.Equal(t, int32(2), fp.calls.Load())
}

func TestRefreshIsBoundedByItsContext(t *testing.T) {
	fp := &fakeProvider{calls: new(atomic.Int32), gate: make(chan struct{})}
	c := New(Config{Build: perProvider(map[string]*fakeProvider{"p": fp})})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, c.Refresh(ctx, "p"), context.DeadlineExceeded)
}

func TestThePickerFlagSurvivesIntoTheCatalog(t *testing.T) {
	fp := &fakeProvider{calls: new(atomic.Int32), list: []provider.ModelInfo{
		{ID: "shown", Entry: models.Entry{Context: models.Context{Default: 1}}}, {ID: "kept-out", Entry: models.Entry{Context: models.Context{Default: 1}, Hidden: true}},
	}}
	c := New(Config{Build: perProvider(map[string]*fakeProvider{"p": fp})})
	require.NoError(t, c.Refresh(context.Background(), "p"))
	e, ok := models.Lookup(c.Snapshot(), "p", "kept-out")
	require.True(t, ok)
	require.True(t, e.Hidden)
	e, _ = models.Lookup(c.Snapshot(), "p", "shown")
	require.False(t, e.Hidden)
}

// A model id once written as system.provider made the want record a build
// error under that id, and the row stayed in @models for good.
func TestANameThatIsNotAProviderNeverLandsInTheCatalog(t *testing.T) {
	var builds atomic.Int32
	known := func(name string) bool { return name == "anthropic" }
	build := func(name string) (provider.Provider, error) {
		builds.Add(1)
		return nil, errors.New("unknown provider: " + name)
	}
	c := New(Config{Build: build, Known: known, Now: newClock().Now})
	c.Want("claude-opus-5-5", "m")
	<-c.list("claude-opus-5-5")
	_, ok := models.ProviderStatus(c.Snapshot(), "claude-opus-5-5")
	require.False(t, ok)
	require.Zero(t, builds.Load(), "a stranger is never built")
}

func TestStrangersLeftByAnOlderDaemonAreDroppedAtBoot(t *testing.T) {
	root := t.TempDir()
	st, f := openModelsStore(t, root)
	old := New(Config{Form: f})
	old.publish("claude-opus-5-5", models.Provider{AttemptedAt: 7, Error: "unknown provider: \"claude-opus-5-5\""})
	old.publish("anthropic", models.Provider{IR: models.IRVersion, RefreshedAt: 7, Node: models.NewNode(map[string]models.Entry{"claude-opus-5-5": {Context: models.Context{Default: 1_000_000}}})})

	f = st.reopen(t)
	c := New(Config{Form: f, Known: func(name string) bool { return name == "anthropic" }})
	_, ok := models.ProviderStatus(c.Snapshot(), "claude-opus-5-5")
	require.False(t, ok)
	require.Equal(t, 1_000_000, limitOf(c, "anthropic", "claude-opus-5-5"))

	f = st.reopen(t)
	snap, _ := f.Snapshot()
	_, ok = models.ProviderStatus(snap, "claude-opus-5-5")
	require.False(t, ok, "the drop is stored, not only served")
}

// The entries a 0.57 daemon wrote have no IR version: their numbers are
// dropped at boot, and the first listing writes them again in the new shape.
func TestPreIREntriesAreDroppedAtBootAndRelisted(t *testing.T) {
	root := t.TempDir()
	st, f := openModelsStore(t, root)
	old := json.RawMessage(`{"refreshed_at":7,"models":{"gpt-4.1":{"context":{"default":1047576},"source":"api"}}}`)
	snap, _ := f.Snapshot()
	_, _, err := f.ApplyEffect(form.Build(snap, map[string]json.RawMessage{"openai": old}, nil), 0)
	require.NoError(t, err)

	f = st.reopen(t)
	fp := &fakeProvider{calls: new(atomic.Int32), list: []provider.ModelInfo{{ID: "gpt-4.1", Entry: models.Entry{Context: models.Context{Default: 1_047_576}}}}}
	c := New(Config{Form: f, Build: func(string) (provider.Provider, error) { return fp, nil }, Providers: func() []string { return []string{"openai"} }})
	_, ok := c.Snapshot().Get("openai")
	require.False(t, ok, "the old shape is gone before anything reads it")

	require.NoError(t, c.Refresh(context.Background(), "openai"))
	require.Equal(t, 1_047_576, limitOf(c, "openai", "gpt-4.1"))
	require.True(t, models.Current(c.Snapshot(), "openai"))
}

type catalogOffProvider struct {
	*fakeProvider
}

func (catalogOffProvider) CatalogOff() bool { return true }

// Defends #118: a catalog-off provider records CatalogOff without error,
// preserves wanted models, and unconfigured presets are pruned by Known.
func TestCatalogOffProviderRecordsStateAndUnconfiguredPresetIsPruned(t *testing.T) {
	root := t.TempDir()
	st, f := openModelsStore(t, root)
	staleGateway, _ := json.Marshal(models.Provider{
		IR:          models.IRVersion,
		AttemptedAt: 1000,
		Error:       "gateway: no base_url: set FIGARO_GATEWAY_BASE_URL or base_url in providers/gateway.toml",
	})
	snap, _ := f.Snapshot()
	_, _, err := f.ApplyEffect(form.Build(snap, map[string]json.RawMessage{"gateway": staleGateway}, nil), 0)
	require.NoError(t, err)

	offProv := catalogOffProvider{fakeProvider: &fakeProvider{
		calls: new(atomic.Int32),
		list: []provider.ModelInfo{
			{ID: "claude-sonnet-4-6", Entry: models.Entry{Context: models.Context{Default: 200_000}}},
		},
	}}
	c := New(Config{
		Form:      st.reopen(t),
		Build:     func(name string) (provider.Provider, error) { return offProv, nil },
		Providers: func() []string { return []string{"tdf-claude"} },
		Known:     func(name string) bool { return name == "tdf-claude" },
	})
	_, hasGateway := c.Snapshot().Get("gateway")
	require.False(t, hasGateway, "unconfigured preset must be pruned from @models")

	c.Want("tdf-claude", "custom-outfit-model")
	require.NoError(t, c.Refresh(context.Background(), "tdf-claude"))

	status, ok := models.ProviderStatus(c.Snapshot(), "tdf-claude")
	require.True(t, ok)
	require.True(t, status.CatalogOff)
	require.Empty(t, status.Error)

	_, hasConfigured := models.Lookup(c.Snapshot(), "tdf-claude", "claude-sonnet-4-6")
	require.True(t, hasConfigured)
	_, hasWanted := models.Lookup(c.Snapshot(), "tdf-claude", "custom-outfit-model")
	require.True(t, hasWanted)
}

func TestAFailingProviderIsRetriedOnlyAfterTheRetryWindowNotEveryTick(t *testing.T) {
	clk := newClock()
	fp := &fakeProvider{calls: new(atomic.Int32), err: errors.New("down")}
	tk := make(ticks)
	c := New(Config{
		Build:     perProvider(map[string]*fakeProvider{"p": fp}),
		Providers: func() []string { return []string{"p"} },
		Interval:  fixedInterval(time.Minute),
		Retry:     10 * time.Minute,
		Now:       clk.Now,
		After:     tk.after,
	})
	runCatalog(t, c)
	tick := <-tk
	waitFor(t, func() bool { return fp.calls.Load() == 1 })
	waitFor(t, func() bool {
		st, _ := models.ProviderStatus(c.Snapshot(), "p")
		return st.Error != "" && !c.inflight("p")
	})

	for i := 0; i < 3; i++ {
		clk.advance(2 * time.Minute)
		tick <- clk.Now()
		tick = <-tk
	}
	require.Equal(t, int32(1), fp.calls.Load())

	clk.advance(5 * time.Minute)
	tick <- clk.Now()
	<-tk
	waitFor(t, func() bool { return fp.calls.Load() == 2 })
}
