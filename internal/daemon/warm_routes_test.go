package daemon

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/angelus"
	providerPkg "github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

type closeWatchedBackend struct {
	*store.XwalBackend
	log               *eventLog
	closed, abandoned atomic.Bool
	closeTook         atomic.Int64
}

func (b *closeWatchedBackend) Close() error {
	b.log.add("store closing")
	b.closed.Store(true)
	start := time.Now()
	defer func() { b.closeTook.Store(int64(time.Since(start))) }()
	return b.XwalBackend.Close()
}

func (b *closeWatchedBackend) Abandon() error {
	b.abandoned.Store(true)
	return b.XwalBackend.Abandon()
}

const testWarmStopBudget = 300 * time.Millisecond

// How long a stop that wrongly skips the warm gets to show it by closing the
// store. Only a broken stop is timed by this; a correct one waits on events.
const stopSkipsTheWarmWithin = 100 * time.Millisecond

// Building a provider can start the embedded hush agent (copilot resolves its
// token while building), and the daemon claims the agent when that start
// finishes. The stop waits for a warm build in flight, so the claim lands
// before the store closes, but only until the warm's stop budget runs out: a
// build that outlasts the shutdown join would leave the store abandoned with
// its unclean mark. Once the daemon is stopping, the warm starts no further
// builds. The budget runs on a clock the test fires, so no row depends on how
// fast the machine is.
var warmRouteRows = []struct {
	name       string
	providers  []string
	stopDuring string
	buildEnds  bool
	stopFirst  bool
	wantEvents []string
}{
	{name: "the daemon is serving", providers: []string{"copilot", "anthropic"}, wantEvents: []string{"built copilot", "built anthropic", "store closing"}},
	{name: "the daemon stops during a build that ends within the budget", providers: []string{"copilot", "anthropic"}, stopDuring: "copilot", buildEnds: true, wantEvents: []string{"built copilot", "store closing"}},
	{name: "the daemon stops during a build slower than the budget", providers: []string{"copilot", "anthropic"}, stopDuring: "copilot", wantEvents: []string{"budget ran out", "store closing"}},
	{name: "the daemon stopped before the warm", providers: []string{"copilot", "anthropic"}, stopFirst: true, wantEvents: []string{"store closing"}},
}

func TestTheStopWaitsForARouteWarmWithinItsBudget(t *testing.T) {
	for _, row := range warmRouteRows {
		t.Run(row.name, func(t *testing.T) {
			log := &eventLog{}
			backend := &closeWatchedBackend{XwalBackend: store.NewTestBackend(t), log: log}
			a := angelus.New(angelus.Config{RuntimeDir: t.TempDir(), Backend: backend})
			ctx := a.ServingContext(context.Background())
			if row.stopFirst {
				a.Stop()
			}

			armed := make(chan time.Duration, 1)
			budgetOut := make(chan time.Time)
			after := func(d time.Duration) <-chan time.Time {
				armed <- d
				return budgetOut
			}
			inBuild := make(chan struct{})
			buildEnd := make(chan struct{})
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			allBuilt := make(chan struct{})
			var builds atomic.Int32
			build := func(name string, _ providerPkg.Knobs) (providerPkg.Provider, error) {
				if name == row.stopDuring {
					close(inBuild)
					select {
					case <-buildEnd:
					case <-release:
						return nil, nil
					}
				}
				log.add("built " + name)
				if int(builds.Add(1)) == len(row.providers) {
					close(allBuilt)
				}
				return nil, nil
			}

			warmRoutes(ctx, a, build, row.providers, testWarmStopBudget, after)

			switch {
			case row.stopDuring != "":
				<-inBuild
				stopped := make(chan struct{})
				go func() {
					defer close(stopped)
					a.Shutdown(0)
				}()
				select {
				case d := <-armed:
					if d != testWarmStopBudget {
						t.Fatalf("the stop armed a budget of %s, want %s", d, testWarmStopBudget)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the stop never armed the warm's budget")
				}
				time.Sleep(stopSkipsTheWarmWithin)
				if got := log.snapshot(); len(got) > 0 {
					t.Fatalf("the stop went on to %q while a warm build was in flight within its budget", got)
				}
				let := time.Now()
				if row.buildEnds {
					close(buildEnd)
				} else {
					log.add("budget ran out")
					close(budgetOut)
				}
				select {
				case <-stopped:
				case <-time.After(10 * time.Second):
					t.Fatal("the stop did not return")
				}
				t.Logf("the stop returned %s after the warm let it go, the store's close %s of that", time.Since(let), time.Duration(backend.closeTook.Load()))
			case row.stopFirst:
				a.Shutdown(0)
			default:
				select {
				case <-allBuilt:
				case <-time.After(10 * time.Second):
					t.Fatal("the warm did not build every provider")
				}
				a.Shutdown(0)
			}

			if backend.abandoned.Load() || !backend.closed.Load() {
				t.Fatalf("store closed=%v abandoned=%v, want a clean close", backend.closed.Load(), backend.abandoned.Load())
			}
			if got := log.snapshot(); !slices.Equal(got, row.wantEvents) {
				t.Fatalf("events %q, want %q", got, row.wantEvents)
			}
		})
	}
}
