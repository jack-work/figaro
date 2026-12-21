package angelus_test

import (
	"encoding/json"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/sdk"
)

// A fork's runtime.route is its own system.provider and system.model, whatever
// the route at its cut was. 12-20: three forks of a rerouted parent at :1, -O
// naming the parent's current route, were born on copilot and still showed the
// turn-1 route (rou2) until an owner reroute.

var forkBirthRouteOutfits = map[string]string{
	"ra": "[system]\nprovider = \"pa\"\nmodel = \"ma\"\n",
	"rb": "[system]\nprovider = \"pb\"\nmodel = \"mb\"\n",
	"rc": "[system]\nprovider = \"pc\"\nmodel = \"mc\"\n",
}

var forkBirthRouteRows = []struct {
	name   string
	caller string
	turn   uint64
	outfit string
	want   string
	route  string
}{
	{name: "interior fork, -O the parent's head route, by a figaro", caller: "figaro", turn: 1, outfit: "rb", want: "pb/mb", route: `["pb","mb"]`},
	{name: "interior fork, -O the parent's head route, by the owner", caller: "owner", turn: 1, outfit: "rb", want: "pb/mb", route: `["pb","mb"]`},
	{name: "head fork, -O the parent's head route", caller: "figaro", turn: 0, outfit: "rb", want: "pb/mb", route: `["pb","mb"]`},
	{name: "interior fork by the owner, no -O, keeps the cut's route", caller: "owner", turn: 1, outfit: "", want: "pa/ma", route: `["pa","ma"]`},
	{name: "interior fork by a figaro, no -O, bounded to the parent's live route", caller: "figaro", turn: 1, outfit: "", want: "pb/mb", route: `["pb","mb"]`},
	{name: "head fork, no -O, keeps the parent's route", caller: "figaro", turn: 0, outfit: "", want: "pb/mb", route: `["pb","mb"]`},
	{name: "interior fork, -O another route", caller: "figaro", turn: 1, outfit: "rc", want: "pc/mc", route: `["pc","mc"]`},
	{name: "head fork, -O another route", caller: "figaro", turn: 0, outfit: "rc", want: "pc/mc", route: `["pc","mc"]`},
}

// The parent is born on ra, answers one turn, and is rerouted to rb by the
// owner before every fork.
func TestAForkBirthStampsTheRouteOfItsOwnProviderAndModel(t *testing.T) {
	for _, row := range forkBirthRouteRows {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(dir+"/outfits", 0o700))
			require.NoError(t, os.WriteFile(dir+"/config.toml", []byte("default_outfit = \"ra\"\n"), 0o600))
			for name, body := range forkBirthRouteOutfits {
				require.NoError(t, os.WriteFile(dir+"/outfits/"+name+".toml", []byte(body), 0o600))
			}
			var mu sync.Mutex
			var calls []string
			recording := func(cfg *angelus.ServerConfig) {
				cfg.ProviderFactory = func(name string, k provider.Knobs) (provider.Provider, error) {
					mu.Lock()
					calls = append(calls, name+"/"+k.Model)
					mu.Unlock()
					return &mockProviderForIntegration{}, nil
				}
			}
			a, acli, ctx, hs := daemonWithProvider(t, dir, nil, func() provider.Provider { return &mockProviderForIntegration{} }, recording)

			born, err := acli.Create(ctx, []string{"ra"}, nil)
			require.NoError(t, err)
			parent := born.FigaroID
			require.NoError(t, promptOn(ctx, a, parent, "turn one"))
			waitIdle(t, a, parent)
			_, err = acli.Reroute(ctx, rpc.RerouteRequest{FigaroID: parent, Outfits: []string{"rb"}})
			require.NoError(t, err)

			req := rpc.ForkRequest{FigaroID: parent, AtTurn: row.turn}
			if row.outfit != "" {
				req.Outfits = []string{row.outfit}
			}
			raw, err := json.Marshal(req)
			require.NoError(t, err)
			if row.caller == "figaro" {
				caller, err := acli.Create(ctx, []string{"ra"}, nil)
				require.NoError(t, err)
				ownerSets(t, a, caller.FigaroID, map[string]any{"system.grants.outfits": []string{"*"}})
				raw, err = rpc.WithCaller(req, caller.FigaroID, nil)
				require.NoError(t, err)
			}
			out, err := hs.Map[rpc.MethodFork](asOwner(), raw)
			require.NoError(t, err)
			child := out.(rpc.ForkResponse).Alternative

			snap, err := a.Backend.FormState(child)
			require.NoError(t, err)
			route, ok := snap.Get(form.RouteKey)
			require.True(t, ok, "the fork has no runtime.route")
			require.JSONEq(t, row.route, string(route), "runtime.route at birth")
			subject := func() string {
				p, m := snap.Lookup("system.provider"), snap.Lookup("system.model")
				require.NotNil(t, p)
				require.NotNil(t, m)
				return *p + "/" + *m
			}
			require.Equal(t, row.want, subject(), "system.provider/model at birth")

			mu.Lock()
			before := len(calls)
			mu.Unlock()
			f, err := sdk.DialAria(ariaAddr(a, child), nil)
			require.NoError(t, err)
			defer f.Close()
			_, _, err = f.Qua(ctx, "first", nil)
			require.NoError(t, err)
			waitIdle(t, a, child)
			mu.Lock()
			first := append([]string(nil), calls[before:]...)
			mu.Unlock()
			require.Equal(t, []string{row.want}, first, "the provider of the fork's first call")
		})
	}
}
