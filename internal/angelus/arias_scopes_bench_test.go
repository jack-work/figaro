package angelus

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

func narrowScopes(tb testing.TB, s ariasStore, n, reads int) []string {
	tb.Helper()
	ids := s.live[:n]
	for j, id := range ids {
		var scopes []string
		for k := range reads {
			scopes = append(scopes, "read:aria:"+s.live[(j*reads+k)%len(s.live)])
		}
		g, _ := json.Marshal(scopes)
		if _, err := s.backend.ApplyForm(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.ScopesKey: g}, nil)); err != nil {
			tb.Fatal(err)
		}
	}
	return ids
}

func distinctScopes(tb testing.TB, s ariasStore, n int) []string {
	tb.Helper()
	ids := s.live[:n]
	for j, id := range ids {
		scopes := []string{"read:*"}
		for k, verb := range []string{"send", "fork", "set", "kill", "listen", "decide"} {
			if j&(1<<k) != 0 {
				scopes = append(scopes, verb+":*")
			}
		}
		g, _ := json.Marshal(scopes)
		if _, err := s.backend.ApplyForm(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.ScopesKey: g}, nil)); err != nil {
			tb.Fatal(err)
		}
	}
	return ids
}

// What @arias costs when its callers hold different scopes, so no two share a
// view: ten opening one after another, ten at once, and the heap each kept
// view holds.
func BenchmarkAriasDistinctScopes(b *testing.B) {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Cleanup(func() { slog.SetDefault(old) })

	for _, size := range []struct{ live, reaped int }{{1250, 5250}, {1250, 15250}} {
		s := ariasStoreOf(b, size.live, size.reaped)
		name := fmt.Sprintf("%d-of-%d", size.live, size.live+size.reaped)
		ids := distinctScopes(b, s, 50)
		h := s.handlers(b)
		openArias(b, h, ownerCtx(), rpc.FormRequest{})
		b.Run(name+"/ten-in-a-row", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				fresh := &handlers{angelus: h.angelus}
				for _, id := range ids[:10] {
					openArias(b, fresh, authz.WithToolOf(ownerCtx(), id), rpc.FormRequest{})
				}
			}
		})
		b.Run(name+"/ten-at-once", func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				fresh := &handlers{angelus: h.angelus}
				var wg sync.WaitGroup
				for _, id := range ids[:10] {
					wg.Add(1)
					go func() {
						defer wg.Done()
						openArias(b, fresh, authz.WithToolOf(ownerCtx(), id), rpc.FormRequest{})
					}()
				}
				wg.Wait()
			}
		})
		b.Run(name+"/fifty-kept-views", func(b *testing.B) {
			var perView float64
			for i := 0; i < b.N; i++ {
				fresh := &handlers{angelus: h.angelus}
				openArias(b, fresh, ownerCtx(), rpc.FormRequest{})
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				for _, id := range ids {
					openArias(b, fresh, authz.WithToolOf(ownerCtx(), id), rpc.FormRequest{})
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				perView = float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)) / float64(len(ids))
				runtime.KeepAlive(fresh)
			}
			b.ReportMetric(perView, "heapB/view")
		})
	}
}

// What a caller who may read only some rows costs: fifty figaros, each
// granted 125 of the 1,250 live rows, the heap each kept view holds.
func BenchmarkAriasNarrowedViews(b *testing.B) {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Cleanup(func() { slog.SetDefault(old) })

	s := ariasStoreOf(b, 1250, 5250)
	ids := narrowScopes(b, s, 50, 125)
	h := s.handlers(b)
	openArias(b, h, ownerCtx(), rpc.FormRequest{})
	b.Run("fifty-kept-views", func(b *testing.B) {
		var perView float64
		for i := 0; i < b.N; i++ {
			fresh := &handlers{angelus: h.angelus}
			openArias(b, fresh, ownerCtx(), rpc.FormRequest{})
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			for _, id := range ids {
				openArias(b, fresh, authz.WithToolOf(ownerCtx(), id), rpc.FormRequest{})
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			perView = float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)) / float64(len(ids))
			runtime.KeepAlive(fresh)
		}
		b.ReportMetric(perView, "heapB/view")
	})
}
