package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

type succeedLifetimeFixture struct {
	Check []struct {
		Name     string          `json:"name"`
		Caller   string          `json:"caller"`
		PredTTL  *string         `json:"pred_ttl"`
		PredJSON json.RawMessage `json:"pred_ttl_json"`
		Age      string          `json:"age"`
		Argv     []string        `json:"argv"`
		Refused  bool            `json:"refused"`
		ErrorHas []string        `json:"error_has"`
	} `json:"check"`
	Succeed []struct {
		Name         string   `json:"name"`
		Caller       string   `json:"caller"`
		PredTTL      string   `json:"pred_ttl"`
		RoleLinger   string   `json:"role_linger"`
		Argv         []string `json:"argv"`
		Forked       bool     `json:"forked"`
		FailedAt     string   `json:"failed_at"`
		ErrorHas     []string `json:"error_has"`
		SuccessorTTL string   `json:"successor_ttl"`
		WarningHas   string   `json:"warning_has"`
	} `json:"succeed"`
}

func loadSucceedLifetime(t *testing.T) succeedLifetimeFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/succeed_lifetime.json")
	require.NoError(t, err)
	var f succeedLifetimeFixture
	require.NoError(t, json.Unmarshal(raw, &f))
	return f
}

func setBoardKeys(t *testing.T, b *store.XwalBackend, id string, keys map[string]string) {
	t.Helper()
	set := map[string]json.RawMessage{}
	for k, v := range keys {
		set[k], _ = json.Marshal(v)
	}
	snap, err := b.FormState(id)
	require.NoError(t, err)
	_, err = b.ApplyForm(id, form.Build(snap, set, nil))
	require.NoError(t, err)
}

// A figaro's tools only shorten a lifetime, so a linger written from the
// holder's own shell past its system.ttl is refused before anything moves.
func TestSucceedLifetimeCheckRows(t *testing.T) {
	now := time.Date(2026, 12, 18, 5, 0, 0, 0, time.UTC)
	const pred = "a4ca6bf5e6b354aff3266b0798efb030"
	callers := map[string]string{"": "", "self": pred, "other": "eff7b75172aaf051476c88041f7a375f"}
	for _, row := range loadSucceedLifetime(t).Check {
		t.Run(row.Name, func(t *testing.T) {
			plan, err := succeedArgs(t, append(append([]string{"@r"}, row.Argv...), "--", "go")...)
			require.NoError(t, err)
			board := form.Snapshot{}
			raw := row.PredJSON
			if row.PredTTL != nil {
				raw, _ = json.Marshal(*row.PredTTL)
			}
			if raw != nil {
				board = board.Apply(form.Build(board, map[string]json.RawMessage{store.SystemTTLKey: raw}, nil))
			}
			age, err := store.ParseTTL(row.Age)
			require.NoError(t, err)
			caller, ok := callers[row.Caller]
			require.True(t, ok, "unknown caller %q", row.Caller)
			err = refuseLengthenedLifetime(plan, pred, board, now.Add(-age).UnixMilli(), caller, now)
			if !row.Refused {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, want := range row.ErrorHas {
				require.Contains(t, err.Error(), want)
			}
		})
	}
}

func TestSucceedLifetimeRows(t *testing.T) {
	for _, row := range loadSucceedLifetime(t).Succeed {
		t.Run(row.Name, func(t *testing.T) {
			s := seatedPredecessor(t, func(b *store.XwalBackend, _ string, turn uint64) { withTrunks(t, b, turn) })
			setBoardKeys(t, s.backend, s.pred, map[string]string{store.SystemTTLKey: row.PredTTL})
			if row.RoleLinger != "" {
				setBoardKeys(t, s.backend, s.role, map[string]string{succeedLingerKey: row.RoleLinger})
			}
			if row.Caller == "self" {
				t.Setenv("FIGARO_ARIA", s.pred)
			}
			nodes := len(s.backend.Nodes())
			plan, err := succeedArgs(t, append(append([]string{s.role}, row.Argv...), "--", "you hold the seat")...)
			require.NoError(t, err)
			r, err := succeedVerb(s.ctx, s.acli, plan, succeedHooks{})
			require.Equal(t, row.Forked, r.Forked, "forked: %v", err)
			require.Equal(t, row.FailedAt, r.FailedAt, "error: %v", err)
			for _, want := range row.ErrorHas {
				require.ErrorContains(t, err, want)
			}
			if !row.Forked {
				require.Equal(t, nodes, len(s.backend.Nodes()), "a refused succession left a node behind")
				ttl, _ := boardKey(t, s, s.pred, store.SystemTTLKey)
				require.Equal(t, row.PredTTL, ttl, "a refused succession touched the predecessor's lifetime")
				return
			}
			ttl, _ := boardKey(t, s, r.Successor, store.SystemTTLKey)
			require.Equal(t, row.SuccessorTTL, ttl)
			note := ""
			for _, w := range r.Warnings {
				if strings.Contains(w, "is born with system.ttl") {
					note = w
				}
			}
			if row.WarningHas == "" {
				require.Empty(t, note)
			} else {
				require.Contains(t, note, row.WarningHas)
			}
		})
	}
}

func boardKey(t *testing.T, s seated, id, key string) (string, bool) {
	t.Helper()
	snap, err := s.backend.FormState(id)
	require.NoError(t, err)
	v := snap.Lookup(key)
	if v == nil {
		return "", false
	}
	return *v, true
}
