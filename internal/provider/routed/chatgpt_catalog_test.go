package routed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/catalogmaps"
	"github.com/jack-work/figaro/internal/modelcat"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/stretchr/testify/require"
)

type nativeCatalogRoundTrip func(*http.Request) (*http.Response, error)

func (f nativeCatalogRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func nativeCatalogFixture(t *testing.T, respond func(*http.Request) (int, string, http.Header)) *Provider {
	t.Helper()
	source, err := os.ReadFile("../../../examples/providers/chatgpt.toml")
	require.NoError(t, err)
	var file File
	_, err = toml.Decode(string(source), &file)
	require.NoError(t, err)
	spec, err := file.Apply(Spec{Name: t.Name(), Catalog: "/models", Default: Chat, Mapping: catalogmaps.Builtin("generic")})
	require.NoError(t, err)
	spec.Headers["ChatGPT-Account-Id"] = "synthetic-seat"
	p, err := newTested(spec, provider.Knobs{}, staticToken("synthetic-bearer"), nil)
	require.NoError(t, err)
	held := catalogClient
	catalogClient = &http.Client{Transport: nativeCatalogRoundTrip(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "GET", req.Method)
		require.Equal(t, chatgptNativeBase+"/models", req.URL.Scheme+"://"+req.URL.Host+req.URL.Path)
		require.Equal(t, "0.177.4", req.URL.Query().Get("client_version"))
		if req.URL.Query().Get("after_id") == "" {
			require.Equal(t, chatgptNativeBase+chatgptNativeCatalog, req.URL.String())
		}
		deadline, bounded := req.Context().Deadline()
		require.True(t, bounded)
		require.LessOrEqual(t, time.Until(deadline), catalogTimeout)
		require.Equal(t, "Bearer synthetic-bearer", req.Header.Get("Authorization"))
		require.Equal(t, "synthetic-seat", req.Header.Get("ChatGPT-Account-Id"))
		require.Equal(t, "application/json", req.Header.Get("Accept"))
		require.Empty(t, req.Header.Get("OpenAI-Beta"), "inference-only header on the metadata GET")
		require.Empty(t, req.Header.Get("Content-Type"))
		require.Equal(t, "experiential", req.Header.Get("originator"))
		status, body, headers := respond(req)
		return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	t.Cleanup(func() { catalogClient = held })
	return p
}

func TestDirectChatGPTPaginationContract(t *testing.T) {
	data, err := os.ReadFile("testdata/chatgpt-native-pages.json")
	require.NoError(t, err)
	var fixture struct {
		Cases []struct {
			Name          string            `json:"name"`
			Pages         []json.RawMessage `json:"pages"`
			Repeat        int               `json:"repeat"`
			MetadataBytes int               `json:"metadata_bytes"`
			WantIDs       []string          `json:"want_ids"`
			WantError     string            `json:"want_error"`
			WantRequests  int               `json:"want_requests"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(data, &fixture))
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			calls := 0
			previousCursor := ""
			p := nativeCatalogFixture(t, func(req *http.Request) (int, string, http.Header) {
				require.Equal(t, previousCursor, req.URL.Query().Get("after_id"))
				index := calls
				calls++
				var body []byte
				if test.Repeat > 0 {
					previousCursor = fmt.Sprintf("cursor-%d", index)
					body, _ = json.Marshal(map[string]any{"models": []any{map[string]any{"slug": fmt.Sprintf("model-%d", index), "future": strings.Repeat("x", test.MetadataBytes)}}, "has_more": true, "cursor": previousCursor})
				} else {
					require.Less(t, index, len(test.Pages))
					body = test.Pages[index]
					var page struct {
						Cursor string `json:"cursor"`
					}
					require.NoError(t, json.Unmarshal(body, &page))
					previousCursor = page.Cursor
				}
				return 200, string(body), nil
			})
			p.reader, err = catalog.New(p.spec.Mapping.With(&catalog.Mapping{More: "has_more", Cursor: "cursor", CursorParam: "after_id"}), nil)
			require.NoError(t, err)
			_, err = p.validateCatalogOwner()
			require.NoError(t, err)
			at := time.Date(2031, 5, 1, 0, 0, 0, 0, time.UTC)
			old := []catalog.Model{{ID: "old"}}
			sources := p.nativeSnapshot(old, at)
			p.cat.storeEnvelope(map[string]models.Entry{"old": old[0].Entry}, old, sources, "", at)
			listed, err := p.Models(context.Background())
			require.Equal(t, test.WantRequests, calls)
			if test.WantError != "" {
				require.ErrorContains(t, err, test.WantError)
				_, found := p.cat.lookup("old")
				require.True(t, found)
				require.True(t, at.Equal(p.cat.fetchedAt()))
			} else {
				require.NoError(t, err)
				ids := make([]string, len(listed))
				for i, row := range listed {
					ids[i] = row.ID
				}
				require.Equal(t, test.WantIDs, ids)
			}
		})
	}
}

func TestDirectChatGPTSourceExampleDiscoversUnknownModelsWithoutPickerFiltering(t *testing.T) {
	body, err := os.ReadFile("testdata/chatgpt-native.json")
	require.NoError(t, err)
	p := nativeCatalogFixture(t, func(*http.Request) (int, string, http.Header) {
		return 200, string(body), http.Header{"Etag": {`"native-v1"`}}
	})
	listed, err := p.Models(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 2)
	require.Len(t, provider.Pickable(listed), 2)
	e := listed[0].Entry
	require.Zero(t, e.Context.Default)
	require.Nil(t, e.Tools)
	require.Nil(t, e.Images)
	require.Nil(t, e.Auto)
	require.Nil(t, e.PlanUsage)
	require.Empty(t, e.Endpoints)
	require.Equal(t, "unknown", e.Adapter.State)
	require.Equal(t, "unknown", e.Entitlement.State)
	require.Equal(t, "listed", e.Discovery.State)
	require.Contains(t, string(e.ProviderMetadata), "9007199254740993")
	require.Contains(t, string(e.ProviderMetadata), "prompt_template")
	require.Equal(t, models.SourceAPI, e.Source("provider_metadata"))
	require.Equal(t, 12345, listed[1].Context.Default)
	require.NotNil(t, listed[1].Images)
	require.False(t, *listed[1].Images)
	transport, err := p.route(context.Background(), listed[0].ID)
	require.NoError(t, err)
	require.Equal(t, Responses, transport)
	sources := p.CatalogSources()
	require.Len(t, sources, 1)
	require.Equal(t, "memory", sources[0].Persistence)
	require.Equal(t, "chatgpt_native_models", sources[0].Source)
}

func TestDirectChatGPT304FailureAndEmptyRemainDistinct(t *testing.T) {
	status, body := 200, `{"models":[{"slug":"future"}]}`
	p := nativeCatalogFixture(t, func(req *http.Request) (int, string, http.Header) {
		if status == 304 {
			require.Equal(t, `"native-v1"`, req.Header.Get("If-None-Match"))
		}
		return status, body, http.Header{"Etag": {`"native-v1"`}}
	})
	at := time.Date(2031, 5, 2, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return at }
	_, err := p.Models(context.Background())
	require.NoError(t, err)
	fetched := at
	status, body = 304, ""
	at = at.Add(time.Minute)
	listed, err := p.Models(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	source := p.CatalogSources()[0]
	require.Equal(t, fetched, *source.FetchedAt)
	require.Equal(t, at, *source.ValidatedAt)
	status, body = 503, `{"models":[{"slug":"must-not-parse"}]}`
	at = at.Add(time.Minute)
	_, err = p.Models(context.Background())
	require.ErrorContains(t, err, "503")
	source = p.CatalogSources()[0]
	require.Equal(t, fetched, *source.FetchedAt)
	require.Equal(t, at, *source.AttemptedAt)
	require.Equal(t, "upstream_unavailable", *source.ErrorCode)
	require.True(t, source.Stale)
	_, found := p.cat.lookup("future")
	require.True(t, found)
	_, found = p.cat.lookup("must-not-parse")
	require.False(t, found)
	status, body = 200, `{"models":[]}`
	at = at.Add(time.Minute)
	listed, err = p.Models(context.Background())
	require.NoError(t, err)
	require.Empty(t, listed)
	require.True(t, p.CatalogSources()[0].Complete)
	require.Nil(t, p.CatalogSources()[0].ErrorCode)
}

func TestDirectChatGPTRefusesRedirectAndUnsolicited304(t *testing.T) {
	for _, status := range []int{302, 304} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			p := nativeCatalogFixture(t, func(*http.Request) (int, string, http.Header) {
				calls++
				return status, "", http.Header{"Location": {"https://invalid.example/steal"}}
			})
			_, err := p.Models(context.Background())
			require.Error(t, err)
			require.Equal(t, 1, calls)
			require.True(t, p.cat.empty())
			source := p.CatalogSources()[0]
			require.Nil(t, source.FetchedAt)
			require.False(t, source.Complete)
			require.Equal(t, "invalid_response", *source.ErrorCode)
		})
	}
}

func TestDirectChatGPTFailureAndQuarantineReachPublishedModels(t *testing.T) {
	status := 200
	p := nativeCatalogFixture(t, func(*http.Request) (int, string, http.Header) {
		return status, `{"models":[{"slug":"future","large":9007199254740993}]}`, nil
	})
	at := time.Date(2031, 5, 2, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return at }
	c := modelcat.New(modelcat.Config{Build: func(string) (provider.Provider, error) { return p, nil }, Now: func() time.Time { return at }})
	require.NoError(t, c.Refresh(context.Background(), p.Name()))
	old, found := models.Lookup(c.Snapshot(), p.Name(), "future")
	require.True(t, found)
	require.Contains(t, string(old.ProviderMetadata), "9007199254740993")
	status = 503
	at = at.Add(time.Minute)
	require.NoError(t, c.Refresh(context.Background(), p.Name()))
	stale, found := models.Lookup(c.Snapshot(), p.Name(), "future")
	require.True(t, found)
	require.True(t, stale.Discovery.Stale)
	require.Equal(t, old.Discovery.FetchedAt, stale.Discovery.FetchedAt)
	all, err := models.Providers(c.Snapshot())
	require.NoError(t, err)
	require.Equal(t, "upstream_unavailable", *all[p.Name()].Catalogs[0].ErrorCode)
	status = 401
	at = at.Add(time.Minute)
	require.NoError(t, c.Refresh(context.Background(), p.Name()))
	_, found = models.Lookup(c.Snapshot(), p.Name(), "future")
	require.False(t, found)
	all, err = models.Providers(c.Snapshot())
	require.NoError(t, err)
	require.Equal(t, "authentication_required", *all[p.Name()].Catalogs[0].ErrorCode)
}
