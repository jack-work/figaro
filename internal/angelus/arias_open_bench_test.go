package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkauthz"
)

type ariasStore struct {
	backend *store.XwalBackend
	live    []string
	policy  string
}

func ariasStoreOf(tb testing.TB, live, reaped int) ariasStore {
	tb.Helper()
	dir := tb.TempDir()
	backend, err := store.NewXwalBackend(dir, 0)
	if err != nil {
		tb.Fatal(err)
	}
	outfit, err := backend.CreateOutfit("perf", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"system.provider": json.RawMessage(`"perf"`),
		"system.model":    json.RawMessage(`"perf-model"`),
	}, nil))
	if err != nil {
		tb.Fatal(err)
	}
	var s ariasStore
	root, _ := json.Marshal("perf-root")
	for i := range live + reaped {
		id, err := backend.CreateConversation(outfit, store.MintedBy("user:0"))
		if err != nil {
			tb.Fatal(err)
		}
		if i < live {
			s.live = append(s.live, id)
			continue
		}
		if _, err := backend.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{store.ReapedKey: root}, nil)); err != nil {
			tb.Fatal(err)
		}
	}
	if err := backend.Close(); err != nil {
		tb.Fatal(err)
	}
	if s.backend, err = store.NewXwalBackend(dir, 0); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = s.backend.Close() })
	s.policy = filepath.Join(tb.TempDir(), "policy.toml")
	if err := os.WriteFile(s.policy, []byte("[roles.owner]\npermissions = [\"*:*\"]\n[[bind]]\nrole = \"owner\"\nprincipals = [\"user:0\"]\n"), 0o600); err != nil {
		tb.Fatal(err)
	}
	return s
}

func (s ariasStore) handlers(tb testing.TB) *handlers {
	tb.Helper()
	a := &Angelus{Registry: NewRegistry(), Backend: s.backend}
	a.Policies = authz.NewPolicies(jkauthz.Principal{Kind: jkauthz.KindUser, ID: "0"}, StoreFacts(s.backend))
	if err := a.Policies.Reload(s.policy); err != nil {
		tb.Fatal(err)
	}
	return &handlers{angelus: a}
}

func openArias(tb testing.TB, h *handlers, ctx context.Context, req rpc.FormRequest) rpc.FormResponse {
	tb.Helper()
	params, _ := json.Marshal(req)
	out, err := h.callerFormMethod(ctx, rpc.AriasFormID, rpc.MethodForm, params)
	if err != nil {
		tb.Fatal(err)
	}
	resp, ok := out.(rpc.FormResponse)
	if !ok {
		tb.Fatalf("@arias answered %T", out)
	}
	return resp
}

// What opening @arias costs on a store where most conversations are reaped,
// as a real host's is: the first open since the daemon started listing, a new
// caller on a daemon that already answered someone, ten figaros in a row, and
// a reopen that names the version it already holds. The store is reopened
// after it is written and warmed by one open, so its own start-up and the
// writer's background syncs stay out of the numbers.
func BenchmarkAriasOpen(b *testing.B) {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Cleanup(func() { slog.SetDefault(old) })

	for _, size := range []struct{ live, reaped int }{{1250, 5250}, {1250, 15250}} {
		s := ariasStoreOf(b, size.live, size.reaped)
		name := fmt.Sprintf("%d-of-%d", size.live, size.live+size.reaped)
		h := s.handlers(b)
		openArias(b, h, ownerCtx(), rpc.FormRequest{})
		b.Run(name+"/first-open", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				openArias(b, &handlers{angelus: h.angelus}, ownerCtx(), rpc.FormRequest{})
			}
		})
		openArias(b, h, ownerCtx(), rpc.FormRequest{})
		b.Run(name+"/new-caller", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				ctx := authz.WithToolOf(ownerCtx(), s.live[i%len(s.live)])
				openArias(b, h, ctx, rpc.FormRequest{})
			}
		})
		b.Run(name+"/ten-figaros", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				fresh := &handlers{angelus: h.angelus}
				for j := range 10 {
					openArias(b, fresh, authz.WithToolOf(ownerCtx(), s.live[j]), rpc.FormRequest{})
				}
			}
		})
		held := openArias(b, h, ownerCtx(), rpc.FormRequest{})
		b.Run(name+"/reopen", func(b *testing.B) {
			bytes := 0
			for i := 0; i < b.N; i++ {
				resp := openArias(b, h, ownerCtx(), rpc.FormRequest{Since: held.Version, Incarnation: held.Incarnation})
				raw, _ := json.Marshal(resp)
				bytes = len(raw)
			}
			b.ReportMetric(float64(bytes), "B/answer")
		})
	}
}
