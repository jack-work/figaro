package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func benchGrantsWorld(b *testing.B, roles int) (*Angelus, string) {
	b.Helper()
	st, err := store.NewXwalBackend(b.TempDir(), 0)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { st.Close() })
	until := time.Now().Add(time.Hour)
	entries := func(n int) json.RawMessage {
		var gs []form.PathGrant
		for i := range n {
			gs = append(gs, form.PathGrant{Path: fmt.Sprintf("/srv/tree%d", i), Mode: "ro", Until: until})
		}
		raw, _ := json.Marshal(gs)
		return raw
	}
	holder, _, err := st.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: entries(2)}, nil))
	if err != nil {
		b.Fatal(err)
	}
	target, _ := json.Marshal(holder)
	for range roles {
		if _, _, err := st.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"target-aria": target, form.PathGrantsKey: entries(3)}, nil)); err != nil {
			b.Fatal(err)
		}
	}
	for range 200 {
		if _, _, err := st.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"target-aria": json.RawMessage(`"elsewhere"`)}, nil)); err != nil {
			b.Fatal(err)
		}
	}
	st.SeedRoles(context.Background(), 0)
	return &Angelus{Backend: st}, holder
}

func BenchmarkGrantsAtBoxOpen(b *testing.B) {
	for _, roles := range []int{0, 1, 5} {
		b.Run(fmt.Sprintf("roles=%d", roles), func(b *testing.B) {
			a, holder := benchGrantsWorld(b, roles)
			if _, err := a.pathGrants(holder, time.Now()); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := a.pathGrants(holder, time.Now()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkOneFormReadAsTheCopyDesignWouldDo(b *testing.B) {
	a, holder := benchGrantsWorld(b, 5)
	b.ReportAllocs()
	for b.Loop() {
		snap, err := a.Backend.FormState(holder)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := form.PathGrants(snap); err != nil {
			b.Fatal(err)
		}
	}
}
