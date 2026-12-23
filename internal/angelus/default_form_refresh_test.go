package angelus_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/provider"
)

type birthCase struct {
	Name         string                `json:"name"`
	Outfits      []string              `json:"outfits"`
	Edit         map[string]string     `json:"edit"`
	Configure    *rpc.ConfigureRequest `json:"configure"`
	OutfitReload bool                  `json:"outfit_reload"`
	Refused      bool                  `json:"refused"`
	Restart      bool                  `json:"restart"`
	AwaitFold    string                `json:"await_fold"`
	Patch        map[string]string     `json:"patch"`
	HandPatch    map[string]string     `json:"hand_patch"`
	Want         struct {
		Birth  string   `json:"birth"`
		Parent string   `json:"parent"`
		Route  []string `json:"route"`
	} `json:"want"`
}

type providerCall struct {
	mockProviderForIntegration
	name string
	mu   *sync.Mutex
	last *[]string
}

func (p *providerCall) Name() string { return p.name }

func (p *providerCall) Send(ctx context.Context, in provider.SendInput, bus provider.Bus) error {
	model := ""
	if v := in.Snapshot.Lookup("system.model"); v != nil {
		model = *v
	}
	p.mu.Lock()
	*p.last = []string{p.name, model}
	p.mu.Unlock()
	return p.mockProviderForIntegration.Send(ctx, in, bus)
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		body = strings.ReplaceAll(body, "SELF", strconv.Itoa(os.Getuid()))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
}

// Defends one route per birth: the parent form, the board, runtime.route, the
// provider's knobs and the call itself all name the same provider and model.
func TestABirthFollowsTheDefaultOutfitAsReloaded(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "default_form_refresh.json"))
	require.NoError(t, err)
	var fx struct {
		Before map[string]string `json:"before"`
		Births []birthCase       `json:"births"`
	}
	require.NoError(t, json.Unmarshal(raw, &fx))
	for _, c := range fx.Births {
		t.Run(c.Name, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, fx.Before)
			var mu sync.Mutex
			var built, called []string
			recording := func(cfg *angelus.ServerConfig) {
				cfg.ProviderFactory = func(name string, k provider.Knobs) (provider.Provider, error) {
					mu.Lock()
					defer mu.Unlock()
					built = []string{name, k.Model}
					return &providerCall{name: name, mu: &mu, last: &called}, nil
				}
			}
			a, acli, ctx, _ := daemonWithProvider(t, dir, nil, nil, recording)
			parentOf := func(id string) string {
				n, ok := a.Backend.Node(id)
				require.True(t, ok)
				return n.Parent
			}
			first, err := acli.Create(ctx, c.Outfits, nil)
			require.NoError(t, err)

			firstParent := parentOf(first.FigaroID)
			writeTree(t, dir, c.Edit)
			if c.HandPatch != nil {
				_, err = a.Backend.ApplyForm(firstParent, *rawPatch(c.HandPatch))
				require.NoError(t, err)
			}
			if c.Restart {
				acli.Close()
				a.Shutdown(0)
				a, acli, ctx, _ = daemonWithProvider(t, dir, nil, nil, recording)
			}
			if c.Configure != nil {
				_, err = acli.Configure(ctx, *c.Configure)
			}
			if c.OutfitReload {
				_, err = acli.OutfitReload(ctx)
			}
			require.Equal(t, c.Refused, err != nil, "reload: %v", err)

			if c.AwaitFold != "" {
				require.Eventually(t, func() bool {
					fold, err := acli.OutfitForm(ctx, "")
					v := fold.Lookup("system.model")
					return err == nil && v != nil && *v == c.AwaitFold
				}, 10*time.Second, 20*time.Millisecond, "the daemon never folded the edit")
			}

			var patch *rpc.FormPatch
			if c.Patch != nil {
				patch = rawPatch(c.Patch)
			}
			second, err := acli.Create(ctx, c.Outfits, patch)
			if c.Want.Birth != "" {
				require.ErrorContains(t, err, c.Want.Birth)
				return
			}
			require.NoError(t, err)
			mu.Lock()
			atBirth := built
			mu.Unlock()
			require.NoError(t, promptOn(ctx, a, second.FigaroID, "hello"))
			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return called != nil
			}, time.Minute, 20*time.Millisecond, "the prompt reached no provider")

			parent := map[bool]string{true: "shared", false: "new"}[firstParent == parentOf(second.FigaroID)]
			snap, err := a.Backend.FormState(second.FigaroID)
			require.NoError(t, err)
			board := []string{*snap.Lookup("system.provider"), *snap.Lookup("system.model")}
			var route []string
			kept, _ := snap.Get("runtime.route")
			require.NoError(t, json.Unmarshal(kept, &route))
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, c.Want.Parent, parent, "parent form")
			require.Equal(t, c.Want.Route, board, "board")
			require.Equal(t, c.Want.Route, route, "runtime.route")
			require.Equal(t, c.Want.Route, atBirth, "provider as built at the birth")
			require.Equal(t, c.Want.Route, called, "provider call")
		})
	}
}
