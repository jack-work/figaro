package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/form/replica"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/sdk"
)

type fetchCall struct{ since, incarnation uint64 }

type fakeDaemon struct {
	calls   chan fetchCall
	answers chan *rpc.FormResponse
}

func newFakeDaemon() *fakeDaemon {
	return &fakeDaemon{calls: make(chan fetchCall, 8), answers: make(chan *rpc.FormResponse, 8)}
}

func (d *fakeDaemon) fetch(ctx context.Context, _ string, since, incarnation uint64) (*rpc.FormResponse, error) {
	d.calls <- fetchCall{since, incarnation}
	select {
	case resp := <-d.answers:
		return resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func noSet(context.Context, rpc.SetRequest) (*rpc.SetResponse, error) { return nil, nil }

func snapOf(t *testing.T, keys map[string]string) form.Snapshot {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range keys {
		raw[k], _ = json.Marshal(v)
	}
	return form.Snapshot{}.Apply(form.Build(form.Snapshot{}, raw, nil))
}

func ariasCache(t *testing.T) *formCache {
	t.Helper()
	t.Setenv("FIGARO_CACHE_DIR", t.TempDir())
	return formCacheOf(sdk.Addr{Endpoint: transport.Endpoint{Scheme: "unix", Address: "/run/test.sock"}, ID: rpc.AriasFormID})
}

func shownKey(r *replica.Replica, key string) string {
	v, _ := r.Shown().Get(key)
	var s string
	_ = json.Unmarshal(v, &s)
	return s
}

func pollFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 5s for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTheListPaintsFromTheCacheBeforeTheDaemonAnswersThenTakesOnlyTheDelta(t *testing.T) {
	cache := ariasCache(t)
	cache.save(cachedForm{Incarnation: 7, Version: 40, Snapshot: snapOf(t, map[string]string{"arias.a.mantra": "cached", "arias.b.mantra": "kept"})})
	daemon := newFakeDaemon()
	tr := newResumingTransport(cache, daemon.fetch, noSet, nil)
	r := replica.New("pit-test", tr, replica.Options{})
	t.Cleanup(r.Close)
	r.Reload()

	select {
	case <-r.Ready():
	case <-time.After(2 * time.Second):
		t.Fatal("the pit waited on the daemon although a cached list was on disk")
	}
	if got := shownKey(r, "arias.a.mantra"); got != "cached" {
		t.Fatalf("the first paint shows %q, want the cached row", got)
	}
	call := <-daemon.calls
	if call != (fetchCall{since: 40, incarnation: 7}) {
		t.Fatalf("the resume asked for %+v, want since 40 in incarnation 7", call)
	}
	mantra, _ := json.Marshal("fresh")
	daemon.answers <- &rpc.FormResponse{Incarnation: 7, Version: 41, Delta: true, Patches: []rpc.FormVersionedPatch{
		{Version: 41, Patch: form.Build(form.Snapshot{}, map[string]json.RawMessage{"arias.a.mantra": mantra}, nil)},
	}}
	pollFor(t, "the delta to land", func() bool { return shownKey(r, "arias.a.mantra") == "fresh" })
	if got := shownKey(r, "arias.b.mantra"); got != "kept" {
		t.Fatalf("a row the delta did not touch reads %q after it, want kept", got)
	}
	held, ok := cache.load()
	if !ok || held.Version != 41 || held.Incarnation != 7 {
		t.Fatalf("the cache holds %+v after the delta, want version 41 of incarnation 7", held)
	}
}

func TestANewIncarnationReplacesTheCachedList(t *testing.T) {
	cache := ariasCache(t)
	cache.save(cachedForm{Incarnation: 7, Version: 40, Snapshot: snapOf(t, map[string]string{"arias.gone.mantra": "stale"})})
	daemon := newFakeDaemon()
	tr := newResumingTransport(cache, daemon.fetch, noSet, nil)
	r := replica.New("pit-test", tr, replica.Options{})
	t.Cleanup(r.Close)
	r.Reload()
	<-daemon.calls
	daemon.answers <- &rpc.FormResponse{Incarnation: 9, Version: 3, Snapshot: snapOf(t, map[string]string{"arias.new.mantra": "whole"})}
	pollFor(t, "the snapshot to land", func() bool { return shownKey(r, "arias.new.mantra") == "whole" })
	if _, ok := r.Shown().Get("arias.gone.mantra"); ok {
		t.Fatal("a row only the cache held survived a snapshot from a new incarnation")
	}
	if held, _ := cache.load(); held.Incarnation != 9 || held.Version != 3 {
		t.Fatalf("the cache holds incarnation %d version %d, want 9 and 3", held.Incarnation, held.Version)
	}
}

// Views of different readers carry incarnations minted at different times,
// so a whole list from the daemon can name a smaller one than the cache
// holds (a figaro moved from a list of its own to the daemon's shared one).
// The whole list is what the daemon serves this caller now: it replaces the
// cache, or every later open asks with a stale incarnation and reads whole.
func TestAWholeListReplacesTheCacheWhateverItsIncarnation(t *testing.T) {
	cache := ariasCache(t)
	cache.save(cachedForm{Incarnation: 9, Version: 40, Snapshot: snapOf(t, map[string]string{"arias.own.mantra": "narrow"})})
	daemon := newFakeDaemon()
	tr := newResumingTransport(cache, daemon.fetch, noSet, nil)
	r := replica.New("pit-test", tr, replica.Options{})
	t.Cleanup(r.Close)
	r.Reload()
	<-daemon.calls
	daemon.answers <- &rpc.FormResponse{Incarnation: 7, Version: 3, Snapshot: snapOf(t, map[string]string{"arias.shared.mantra": "whole"})}
	pollFor(t, "the snapshot to land", func() bool { return shownKey(r, "arias.shared.mantra") == "whole" })
	if held, _ := cache.load(); held.Incarnation != 7 || held.Version != 3 {
		t.Fatalf("the cache holds incarnation %d version %d, want the daemon's 7 and 3", held.Incarnation, held.Version)
	}
}

func TestWithNoCacheTheFirstReadAsksForTheWholeList(t *testing.T) {
	cache := ariasCache(t)
	daemon := newFakeDaemon()
	tr := newResumingTransport(cache, daemon.fetch, noSet, nil)
	if tr.Primed() {
		t.Fatal("an empty cache primed the pit")
	}
	r := replica.New("pit-test", tr, replica.Options{})
	t.Cleanup(r.Close)
	if call := <-daemon.calls; call != (fetchCall{}) {
		t.Fatalf("with nothing cached the read asked for %+v, want the whole list", call)
	}
	daemon.answers <- &rpc.FormResponse{Version: 5, Snapshot: snapOf(t, map[string]string{"arias.a.mantra": "old daemon"})}
	<-r.Ready()
	if _, ok := cache.load(); ok {
		t.Fatal("a list from a daemon that names no incarnation was cached; a later since would be meaningless to it")
	}
}

func TestOnlyCallerComputedFormsAreCached(t *testing.T) {
	endpoint := transport.Endpoint{Scheme: "unix", Address: "/run/test.sock"}
	if formCacheOf(sdk.Addr{Endpoint: endpoint, ID: "0123456789abcdef"}) != nil {
		t.Fatal("a figaro's own form got a list cache")
	}
	for _, id := range callerComputedForms {
		if formCacheOf(sdk.Addr{Endpoint: endpoint, ID: id}) == nil {
			t.Fatalf("%s has no cache", id)
		}
	}
}

func TestAReopenedAriasPitResumesFromItsCacheAcrossAChangeAndARestart(t *testing.T) {
	t.Setenv("FIGARO_CACHE_DIR", t.TempDir())
	root, err := os.MkdirTemp(os.Getenv("TMPDIR"), "f")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	runDir := filepath.Join(root, "run")
	require.NoError(t, os.MkdirAll(runDir, 0o700))
	seed, err := store.NewXwalBackend(filepath.Join(root, "arias"), 0)
	require.NoError(t, err)
	label, err := seed.CreateOutfit("o", message.Patch{})
	require.NoError(t, err)
	id, err := seed.CreateConversation(label)
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	_, stop := serveStore(t, root, runDir)
	endpoint := transport.UnixEndpoint(filepath.Join(runDir, "angelus.sock"))
	ep := sdk.Addr{Endpoint: endpoint, ID: rpc.AriasFormID}
	cache := formCacheOf(ep)
	mantraIn := func(snap form.Snapshot) string {
		for k, v := range snap.All() {
			if strings.HasSuffix(k, ".id") && strings.Trim(string(v), `"`) == id {
				m, _ := snap.Get(strings.TrimSuffix(k, ".id") + ".mantra")
				return strings.Trim(string(m), `"`)
			}
		}
		return ""
	}
	setMantra := func(m string) {
		t.Helper()
		a, err := sdk.DialAria(sdk.Addr{Endpoint: endpoint, ID: id}, nil)
		require.NoError(t, err)
		defer a.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		raw, _ := json.Marshal(m)
		_, err = a.Set(ctx, form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": raw}, nil), 0)
		require.NoError(t, err)
	}
	openShows := func(want string) cachedForm {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		view, closeView, _, err := openFormViewOn(ctx, cancel, ep, rpc.AriasFormID, "", func() {}, func() {})
		require.NoError(t, err)
		src := view.src.(replicaSource)
		require.Eventually(t, func() bool { return mantraIn(src.Shown()) == want }, 10*time.Second, 20*time.Millisecond, "the pit never showed %q", want)
		require.Eventually(t, func() bool { _, inc, _ := src.Confirmed(); return inc != 0 }, 10*time.Second, 20*time.Millisecond, "the daemon never answered the pit")
		closeView()
		held, ok := cache.load()
		require.True(t, ok, "closing the pit left no cache")
		require.Equal(t, want, mantraIn(held.Snapshot))
		return held
	}

	setMantra("first")
	first := openShows("first")
	setMantra("second")
	second := openShows("second")
	require.Equal(t, first.Incarnation, second.Incarnation, "the same daemon's view changed incarnation between two opens")
	require.Greater(t, second.Version, first.Version)

	stop()
	serveStore(t, root, runDir)
	setMantra("third")
	third := openShows("third")
	require.NotEqual(t, second.Incarnation, third.Incarnation, "a restarted daemon kept the old incarnation")
}

func TestADeltaFromADaemonThatIgnoresTheIncarnationIsReadWhole(t *testing.T) {
	cache := ariasCache(t)
	cache.save(cachedForm{Incarnation: 7, Version: 40, Snapshot: snapOf(t, map[string]string{"arias.a.mantra": "cached"})})
	daemon := newFakeDaemon()
	tr := newResumingTransport(cache, daemon.fetch, noSet, nil)
	r := replica.New("pit-test", tr, replica.Options{})
	t.Cleanup(r.Close)
	r.Reload()
	if call := <-daemon.calls; call.incarnation != 7 {
		t.Fatalf("the resume named incarnation %d, want 7", call.incarnation)
	}
	daemon.answers <- &rpc.FormResponse{Version: 41, Delta: true}
	if call := <-daemon.calls; call != (fetchCall{}) {
		t.Fatalf("after a delta that named no incarnation the pit asked for %+v, want the whole list", call)
	}
	daemon.answers <- &rpc.FormResponse{Version: 41, Snapshot: snapOf(t, map[string]string{"arias.a.mantra": "older daemon"})}
	pollFor(t, "the whole list", func() bool { return shownKey(r, "arias.a.mantra") == "older daemon" })
}

// A pager opens the list many times; the cached copy on disk is decoded once
// per change of the file, not once per open.
func TestAListOpenedAgainInOnePagerIsNotDecodedAgain(t *testing.T) {
	cache := ariasCache(t)
	cache.save(cachedForm{Incarnation: 7, Version: 40, Snapshot: syntheticAriasList(200, 2)})
	if _, ok := cache.load(); !ok {
		t.Fatal("the saved list does not load")
	}
	if allocs := testing.AllocsPerRun(5, func() { cache.load() }); allocs > 20 {
		t.Fatalf("loading an unchanged cached list allocates %.0f objects: it is decoded again", allocs)
	}
	cache.save(cachedForm{Incarnation: 7, Version: 41, Snapshot: syntheticAriasList(10, 0)})
	if held, _ := cache.load(); held.Version != 41 {
		t.Fatalf("after a save the cache loads version %d, want 41", held.Version)
	}
}

// The decoded copy is the file it was read from: another file put in its
// place with the same size and time, as a coarse clock or a copy can leave,
// is read again.
func TestAnotherCacheFileOfTheSameSizeAndTimeIsReadAgain(t *testing.T) {
	cache := ariasCache(t)
	cache.save(cachedForm{Incarnation: 7, Version: 40, Snapshot: snapOf(t, map[string]string{"arias.a.mantra": "first"})})
	if _, ok := cache.load(); !ok {
		t.Fatal("the saved list does not load")
	}
	st, err := os.Stat(cache.path)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := json.Marshal(cachedForm{Incarnation: 7, Version: 41, Snapshot: snapOf(t, map[string]string{"arias.a.mantra": "other"})})
	if len(other) != int(st.Size()) {
		t.Fatalf("the other file is %d bytes, the first %d: not a same-size rewrite", len(other), st.Size())
	}
	tmp := cache.path + ".other"
	if err := os.WriteFile(tmp, other, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, cache.path); err != nil {
		t.Fatal(err)
	}
	if held, _ := cache.load(); held.Version != 41 {
		t.Fatalf("a different file of the same size and time loads as version %d, the copy decoded before", held.Version)
	}
}
