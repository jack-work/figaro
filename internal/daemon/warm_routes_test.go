package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/angelus"
	providerPkg "github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

// Building a provider can start the embedded hush agent (copilot resolves its
// token while building). The daemon writes the agent's claim when that start
// finishes, so a stop that does not wait for the warm exits before the claim
// and the agent outlives the daemon until its TTL. Once the daemon is
// stopping, the warm starts no further builds.
var warmRouteRows = []struct {
	name       string
	providers  []string
	stopDuring string
	stopFirst  bool
	wantBuilt  []string
}{
	{name: "the daemon is serving", providers: []string{"copilot", "anthropic"}, wantBuilt: []string{"copilot", "anthropic"}},
	{name: "the daemon stops during a build", providers: []string{"copilot", "anthropic"}, stopDuring: "copilot", wantBuilt: []string{"copilot"}},
	{name: "the daemon stopped before the warm", providers: []string{"copilot", "anthropic"}, stopFirst: true, wantBuilt: nil},
}

func TestTheStopWaitsForARouteWarmAndStartsNoFurtherBuilds(t *testing.T) {
	for _, row := range warmRouteRows {
		t.Run(row.name, func(t *testing.T) {
			a := angelus.New(angelus.Config{RuntimeDir: t.TempDir(), Backend: store.NewTestBackend(t)})
			ctx := a.ServingContext(context.Background())
			if row.stopFirst {
				a.Stop()
			}

			var mu sync.Mutex
			var built []string
			inBuild := make(chan struct{})
			release := make(chan struct{})
			allBuilt := make(chan struct{})
			build := func(name string, _ providerPkg.Knobs) (providerPkg.Provider, error) {
				if name == row.stopDuring {
					close(inBuild)
					<-release
				}
				mu.Lock()
				built = append(built, name)
				if len(built) == len(row.providers) {
					close(allBuilt)
				}
				mu.Unlock()
				return nil, nil
			}

			warmRoutes(ctx, a, build, row.providers)

			switch {
			case row.stopDuring != "":
				<-inBuild
				stopped := make(chan struct{})
				go func() {
					a.Shutdown(0)
					close(stopped)
				}()
				select {
				case <-stopped:
					close(release)
					t.Fatal("the stop returned while a warm build was in flight")
				case <-time.After(200 * time.Millisecond):
				}
				close(release)
				select {
				case <-stopped:
				case <-time.After(10 * time.Second):
					t.Fatal("the stop did not return after the warm build finished")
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

			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(built, row.wantBuilt) {
				t.Fatalf("built %q, want %q", built, row.wantBuilt)
			}
		})
	}
}
