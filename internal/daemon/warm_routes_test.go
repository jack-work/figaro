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

type closeWatchedBackend struct {
	*store.XwalBackend
	closed, abandoned atomic.Bool
}

func (b *closeWatchedBackend) Close() error {
	b.closed.Store(true)
	return b.XwalBackend.Close()
}

func (b *closeWatchedBackend) Abandon() error {
	b.abandoned.Store(true)
	return b.XwalBackend.Abandon()
}

const testWarmStopBudget = 300 * time.Millisecond

// Building a provider can start the embedded hush agent (copilot resolves its
// token while building), and the daemon claims the agent when that start
// finishes. The stop waits for a warm build in flight, so the claim lands
// before the daemon exits, but only for the warm's stop budget: a build that
// outlasts the shutdown join would leave the store abandoned with its unclean
// mark. Once the daemon is stopping, the warm starts no further builds.
var warmRouteRows = []struct {
	name        string
	providers   []string
	stopDuring  string
	buildTakes  time.Duration
	stopFirst   bool
	wantBuilt   []string
	wantStopAt  time.Duration
	wantStopMax time.Duration
}{
	{name: "the daemon is serving", providers: []string{"copilot", "anthropic"}, wantBuilt: []string{"copilot", "anthropic"}},
	{name: "the daemon stops during a build that ends within the budget", providers: []string{"copilot", "anthropic"}, stopDuring: "copilot", buildTakes: testWarmStopBudget / 2, wantBuilt: []string{"copilot"}, wantStopAt: testWarmStopBudget / 2, wantStopMax: testWarmStopBudget},
	{name: "the daemon stops during a build slower than the budget", providers: []string{"copilot", "anthropic"}, stopDuring: "copilot", buildTakes: time.Hour, wantBuilt: nil, wantStopAt: testWarmStopBudget, wantStopMax: 3 * testWarmStopBudget},
	{name: "the daemon stopped before the warm", providers: []string{"copilot", "anthropic"}, stopFirst: true, wantBuilt: nil},
}

func TestTheStopWaitsForARouteWarmWithinItsBudget(t *testing.T) {
	for _, row := range warmRouteRows {
		t.Run(row.name, func(t *testing.T) {
			backend := &closeWatchedBackend{XwalBackend: store.NewTestBackend(t)}
			a := angelus.New(angelus.Config{RuntimeDir: t.TempDir(), Backend: backend})
			ctx := a.ServingContext(context.Background())
			if row.stopFirst {
				a.Stop()
			}

			var mu sync.Mutex
			var built []string
			inBuild := make(chan struct{})
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			allBuilt := make(chan struct{})
			build := func(name string, _ providerPkg.Knobs) (providerPkg.Provider, error) {
				if name == row.stopDuring {
					close(inBuild)
					select {
					case <-time.After(row.buildTakes):
					case <-release:
						return nil, nil
					}
				}
				mu.Lock()
				defer mu.Unlock()
				built = append(built, name)
				if len(built) == len(row.providers) {
					close(allBuilt)
				}
				return nil, nil
			}

			warmRoutes(ctx, a, build, row.providers, testWarmStopBudget)

			switch {
			case row.stopDuring != "":
				<-inBuild
				start := time.Now()
				a.Shutdown(0)
				took := time.Since(start)
				if took < row.wantStopAt*9/10 {
					t.Fatalf("the stop returned after %s, before the warm build or its budget (%s)", took, row.wantStopAt)
				}
				if took > row.wantStopMax {
					t.Fatalf("the stop took %s, past %s", took, row.wantStopMax)
				}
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
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(built, row.wantBuilt) {
				t.Fatalf("built %q when the stop returned, want %q", built, row.wantBuilt)
			}
		})
	}
}
