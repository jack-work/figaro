package angelus

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
)

type lifetimesByUse struct {
	Forks []struct {
		Name      string         `json:"name"`
		Parent    map[string]any `json:"parent"`
		Patch     map[string]any `json:"patch"`
		Off       bool           `json:"off"`
		ByAFigaro bool           `json:"by_a_figaro"`
		TTL       string         `json:"ttl"`
		Keepalive string         `json:"keepalive"`
	} `json:"forks"`
	ToolSets []struct {
		Name    string         `json:"name"`
		Held    map[string]any `json:"held"`
		Key     string         `json:"key"`
		Value   string         `json:"value"`
		Allowed bool           `json:"allowed"`
	} `json:"tool_sets"`
	Sweeps []struct {
		Name   string `json:"name"`
		Open   bool   `json:"open"`
		Born   string `json:"born"`
		TTLMax string `json:"ttl_max"`
		Kept   bool   `json:"kept"`
	} `json:"sweeps"`
}

func readLifetimesByUse(t *testing.T) (f lifetimesByUse) {
	t.Helper()
	raw, err := os.ReadFile("testdata/lifetimes_by_use.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func rawKeys(t *testing.T, keys map[string]any) map[string]json.RawMessage {
	t.Helper()
	out := map[string]json.RawMessage{}
	for k, v := range keys {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = raw
	}
	return out
}

func TestAnAdHocForkIsBornWithAShortLife(t *testing.T) {
	for _, c := range readLifetimesByUse(t).Forks {
		t.Run(c.Name, func(t *testing.T) {
			hs, b, outfit := fanoutHandlers(t)
			if c.Off {
				never := 0
				hs.h.config.Config.Memory.OwnForkIdleMinutes = &never
			}
			parent, _ := b.CreateConversation(outfit)
			applyKeys(t, b, parent, c.Parent)
			patch := form.Build(form.Snapshot{}, rawKeys(t, c.Patch), nil)
			req := rpc.ForkRequest{FigaroID: parent, Patch: &patch}
			out, err := rpc.ForkResponse{}, error(nil)
			if c.ByAFigaro {
				out, err = callForkAsFigaro(t, hs, parent, req)
			} else {
				out, err = callFork(t, hs, req)
			}
			if err != nil {
				t.Fatal(err)
			}
			born, err := b.FormState(out.Alternative)
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{store.SystemTTLKey: c.TTL, store.SystemKeepaliveKey: c.Keepalive} {
				raw, _ := born.Get(key)
				if got := form.ScalarString(raw); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
}

func TestAToolOnlyShortensHowLongUseHolds(t *testing.T) {
	for _, c := range readLifetimesByUse(t).ToolSets {
		t.Run(c.Name, func(t *testing.T) {
			hs, b, outfit := fanoutHandlers(t)
			id, _ := b.CreateConversation(outfit)
			applyKeys(t, b, id, c.Held)
			patch := form.Build(form.Snapshot{}, rawKeys(t, map[string]any{c.Key: c.Value}), nil)
			raw, _ := json.Marshal(rpc.SetRequest{Patch: patch})
			params, err := rpc.WithAria(raw, id)
			if err != nil {
				t.Fatal(err)
			}
			ctx := authz.WithToolOf(authz.WithEndpoint(inProcess(context.Background()), authz.EndpointLocal), id)
			if _, err := hs.Map[rpc.MethodSet](ctx, params); (err == nil) != c.Allowed {
				t.Fatalf("allowed %v, want %v: %v", err == nil, c.Allowed, err)
			}
		})
	}
}

func TestAnOpenPagerHoldsAFigaroUpToItsLatestEnd(t *testing.T) {
	for _, c := range readLifetimesByUse(t).Sweeps {
		t.Run(c.Name, func(t *testing.T) {
			a, be, removed := ttlSweepFixture(t, "x")
			a.Hubs = newHubs()
			meta := &store.AriaMeta{TTLMS: time.Hour.Milliseconds(), CreatedAtMS: hoursAgo(72)}
			if c.Born != "" {
				age, _ := store.ParseTTL(c.Born)
				end, _ := store.ParseTTL(c.TTLMax)
				meta.CreatedAtMS, meta.TTLMaxMS = time.Now().Add(-age).UnixMilli(), end.Milliseconds()
			}
			be.metas["x"] = meta
			hb := newAriaHub("x")
			a.Hubs.putIfAbsent("x", hb)
			if c.Open {
				hb.add(&follower{}, allChannels)
			}
			sweepNow(a)
			if kept := len(*removed) == 0; kept != c.Kept {
				t.Fatalf("kept %v, want %v", kept, c.Kept)
			}
		})
	}
}
