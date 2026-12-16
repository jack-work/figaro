package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/catalogmaps"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/modelcat"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/provider/routed"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

type discoveryFixture struct {
	Now     time.Time                  `json:"now"`
	Sources map[string]json.RawMessage `json:"sources"`
	Bodies  map[string]struct {
		Status     int               `json:"status"`
		Error      string            `json:"error"`
		Sources    []string          `json:"sources"`
		RawSources []json.RawMessage `json:"raw_sources"`
		Data       []json.RawMessage `json:"data"`
	} `json:"bodies"`
	Cases []struct {
		Name  string `json:"name"`
		Steps []struct {
			Body                string                       `json:"body"`
			Restart             bool                         `json:"restart"`
			WantIDs             []string                     `json:"want_ids"`
			WantError           string                       `json:"want_error"`
			WantSources         []string                     `json:"want_sources"`
			WantAdapters        map[string]string            `json:"want_adapters"`
			WantMetadataNumbers map[string]map[string]string `json:"want_metadata_numbers"`
			WantRefreshedStep   int                          `json:"want_refreshed_step"`
			PlainGolden         string                       `json:"plain_golden"`
		} `json:"steps"`
	} `json:"cases"`
}

type discoveryResolver struct{}

func (discoveryResolver) Resolve() (string, error) { return "synthetic-catalog-token", nil }
func (discoveryResolver) Invalidate(string) error  { return nil }

func discoveryBody(t *testing.T, f discoveryFixture, shared map[string]struct {
	Status int             `json:"http_status"`
	Body   json.RawMessage `json:"body"`
}, name string) (int, []byte) {
	t.Helper()
	if contract, ok := strings.CutPrefix(name, "shared:"); ok {
		c, found := shared[contract]
		require.True(t, found, contract)
		return c.Status, c.Body
	}
	b, found := f.Bodies[name]
	require.True(t, found, name)
	sources := b.RawSources
	for _, key := range b.Sources {
		sources = append(sources, f.Sources[key])
	}
	if sources == nil {
		sources = []json.RawMessage{}
	}
	if b.Data == nil {
		b.Data = []json.RawMessage{}
	}
	envelope := map[string]any{"object": "list", "data": b.Data, "rou2_catalogs": sources}
	if b.Error != "" {
		envelope["error"] = map[string]any{"type": "rou2_error", "code": b.Error, "message": "synthetic failure", "param": nil}
	}
	raw, err := json.Marshal(envelope)
	require.NoError(t, err)
	return b.Status, raw
}

func serveModelsForm(t *testing.T, snapshot func() json.RawMessage) {
	t.Helper()
	root := completionTestDirs(t)
	t.Setenv("FIGARO_CONFIG_DIR", t.TempDir())
	t.Setenv("FIGARO_TROUPE", "")
	fakeRPCServer(t, filepath.Join(root, "angelus.sock"), map[string]jkrpc.HandlerFunc{
		rpc.MethodStatus: func(context.Context, json.RawMessage) (any, error) {
			return rpc.StatusResponse{Build: boot.BuildRevision(), Release: boot.BuildRelease(), Protocol: rpc.ProtocolVersion}, nil
		},
		rpc.MethodAttach: func(_ context.Context, p json.RawMessage) (any, error) {
			var req rpc.AttachRequest
			_ = json.Unmarshal(p, &req)
			if req.FigaroID != models.FormID {
				return nil, errors.New("only @models is served")
			}
			return rpc.AttachResponse{FigaroID: req.FigaroID}, nil
		},
		rpc.MethodForm: func(context.Context, json.RawMessage) (any, error) {
			var resp struct {
				Snapshot json.RawMessage `json:"snapshot"`
				Version  int             `json:"version"`
			}
			resp.Snapshot, resp.Version = snapshot(), 1
			return resp, nil
		},
	})
	resetEndpointCache(t)
}

func TestModelsJSONKeepsDiscoveryStatusThroughTheDaemonSeam(t *testing.T) {
	raw, err := os.ReadFile("testdata/models-discovery.json")
	require.NoError(t, err)
	var f discoveryFixture
	require.NoError(t, json.Unmarshal(raw, &f))
	contract, err := os.ReadFile("../catalog/testdata/subscription-interface.json")
	require.NoError(t, err)
	var sharedFile struct {
		Cases []struct {
			Name string `json:"name"`
			Want struct {
				Status int             `json:"http_status"`
				Body   json.RawMessage `json:"body"`
			} `json:"want"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(contract, &sharedFile))
	shared := map[string]struct {
		Status int             `json:"http_status"`
		Body   json.RawMessage `json:"body"`
	}{}
	for _, c := range sharedFile.Cases {
		shared[c.Name] = struct {
			Status int             `json:"http_status"`
			Body   json.RawMessage `json:"body"`
		}{c.Want.Status, c.Want.Body}
	}

	for _, tc := range f.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var mu sync.Mutex
			status, body, step := 0, []byte(nil), 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				require.Equal(t, "Bearer synthetic-catalog-token", r.Header.Get("Authorization"))
				w.WriteHeader(status)
				_, _ = w.Write(body)
			}))
			defer srv.Close()
			name := "fixture"
			build := func(string) (provider.Provider, error) {
				return routed.New(routed.Spec{Name: name, BaseURL: func() string { return srv.URL }, Catalog: "/models",
					Default: routed.Chat, Mapping: catalogmaps.Builtin("generic"), OpenPresent: func() provider.PresentForm { return store.NewPresentForm() }}, provider.Knobs{}, discoveryResolver{}, nil)
			}
			now := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return f.Now.Add(time.Duration(step) * time.Minute)
			}
			c := modelcat.New(modelcat.Config{Build: build, Now: now})
			var current sync.Mutex
			serveModelsForm(t, func() json.RawMessage {
				current.Lock()
				defer current.Unlock()
				out, err := json.Marshal(c.Snapshot())
				require.NoError(t, err)
				return out
			})
			loaded, err := config.Load(t.TempDir())
			require.NoError(t, err)

			for i, s := range tc.Steps {
				mu.Lock()
				step = i
				status, body = discoveryBody(t, f, shared, s.Body)
				mu.Unlock()
				if s.Restart {
					current.Lock()
					c = modelcat.New(modelcat.Config{Form: c.Form(), Build: build, Now: now})
					current.Unlock()
				}
				require.NoError(t, c.Refresh(context.Background(), name))

				var out bytes.Buffer
				old := stdout
				stdout = &out
				require.NoError(t, runModels(loaded, false, true))
				stdout = old
				dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
				dec.UseNumber()
				var listings []struct {
					Provider    string            `json:"provider"`
					RefreshedAt int64             `json:"refreshed_at"`
					Error       string            `json:"error"`
					Catalogs    []json.RawMessage `json:"rou2_catalogs"`
					Models      []map[string]any  `json:"models"`
				}
				require.NoError(t, dec.Decode(&listings), "step %d: -j must stay parseable", i)
				require.Len(t, listings, 1)
				l := listings[0]

				ids := []string{}
				byID := map[string]map[string]any{}
				for _, m := range l.Models {
					id := m["id"].(string)
					ids = append(ids, id)
					byID[id] = m
				}
				require.ElementsMatch(t, s.WantIDs, ids, "step %d", i)
				if s.WantError == "" {
					require.Empty(t, l.Error, "step %d", i)
				} else {
					require.Contains(t, l.Error, s.WantError, "step %d", i)
					require.NotContains(t, l.Error, "seed-must-not-parse", "step %d", i)
				}
				if s.WantRefreshedStep < 0 {
					require.Zero(t, l.RefreshedAt, "step %d: a failure is not a success time", i)
				} else {
					require.Equal(t, f.Now.Add(time.Duration(s.WantRefreshedStep)*time.Minute).UnixMilli(), l.RefreshedAt, "step %d", i)
				}
				if s.WantSources != nil {
					require.Len(t, l.Catalogs, len(s.WantSources), "step %d", i)
					for j, key := range s.WantSources {
						require.JSONEq(t, string(f.Sources[key]), string(l.Catalogs[j]), "step %d source %d", i, j)
					}
				}
				for id, state := range s.WantAdapters {
					adapter, ok := byID[id]["rou2_adapter"].(map[string]any)
					require.True(t, ok, "%s lost its adapter status", id)
					require.Equal(t, state, adapter["state"])
					require.Equal(t, "unknown", byID[id]["rou2_entitlement"].(map[string]any)["state"])
					require.NotEqual(t, true, byID[id]["hidden"], "%s: a picker hint hid a discovered row", id)
				}
				for id, fields := range s.WantMetadataNumbers {
					metadata := byID[id]["provider_metadata"].(map[string]any)
					for field, want := range fields {
						require.Equal(t, json.Number(want), metadata[field], "%s.%s lost integer precision", id, field)
					}
				}
				if s.PlainGolden != "" {
					var plain bytes.Buffer
					stdout = &plain
					printModels(catalogListings(c.Snapshot(), f.Now.Add(time.Hour), func(string) time.Duration { return 24 * time.Hour }), f.Now.Add(time.Hour))
					stdout = old
					golden := plain.String()
					if os.Getenv("FIGARO_UPDATE_GOLDEN") != "" {
						require.NoError(t, os.WriteFile(s.PlainGolden, []byte(golden), 0o644))
					}
					want, err := os.ReadFile(s.PlainGolden)
					require.NoError(t, err)
					require.Equal(t, string(want), golden)
				}
			}
		})
	}
}
