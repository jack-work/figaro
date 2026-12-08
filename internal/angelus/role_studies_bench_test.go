package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

const benchRoleStudiesKey = "system.role_studies."

type benchStudies struct {
	hs     *Handlers
	b      *store.XwalBackend
	outfit string
}

func newBenchStudies(b *testing.B) benchStudies {
	b.Helper()
	hs, back, outfit := demoteHandlers(b)
	return benchStudies{hs: hs, b: back, outfit: outfit}
}

func (r benchStudies) figaro(b *testing.B) string {
	b.Helper()
	id, err := r.b.CreateConversation(r.outfit)
	if err != nil {
		b.Fatal(err)
	}
	return id
}

func (r benchStudies) cast(b *testing.B, holder, role string) {
	b.Helper()
	body, _ := json.Marshal(rpc.CastRequest{FormID: role})
	raw, err := rpc.WithAria(body, holder)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := r.hs.Map[rpc.MethodCast](inProcess(context.Background()), raw); err != nil {
		b.Fatal(err)
	}
}

func (r benchStudies) form(b *testing.B, keys int) string {
	b.Helper()
	set := map[string]json.RawMessage{}
	for i := 0; i < keys; i++ {
		set[fmt.Sprintf("queue.k%05d", i)] = json.RawMessage(`"v"`)
	}
	set["other"] = json.RawMessage(`"o"`)
	id, _, err := r.b.CreateForm("", form.Build(form.Snapshot{}, set, nil))
	if err != nil {
		b.Fatal(err)
	}
	return id
}

func (r benchStudies) role(b *testing.B, declared int) string {
	b.Helper()
	set := map[string]json.RawMessage{"name": json.RawMessage(`"seat"`)}
	for i := 0; i < declared; i++ {
		switch {
		case i == 0:
			set[benchRoleStudiesKey+r.form(b, 40000)] = json.RawMessage(`["queue.k00001", "other"]`)
		case i == 1:
			set[benchRoleStudiesKey+"@00000000000000000000000000000000"] = json.RawMessage(`null`)
		case i%2 == 0:
			set[benchRoleStudiesKey+r.form(b, 20)] = json.RawMessage(`null`)
		default:
			set[benchRoleStudiesKey+r.form(b, 20)] = json.RawMessage(`["queue.**"]`)
		}
	}
	id, _, err := r.b.CreateForm("", form.Build(form.Snapshot{}, set, nil))
	if err != nil {
		b.Fatal(err)
	}
	return id
}

func BenchmarkRoleStudiesCastBetweenTwoHolders(b *testing.B) {
	for _, declared := range []int{0, 1, 5, 20} {
		b.Run(fmt.Sprintf("declared=%d", declared), func(b *testing.B) {
			r := newBenchStudies(b)
			holders := [2]string{r.figaro(b), r.figaro(b)}
			role := r.role(b, declared)
			r.cast(b, holders[1], role)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r.cast(b, holders[i%2], role)
			}
		})
	}
}

func BenchmarkRoleStudiesCastToFreshHolders(b *testing.B) {
	for _, declared := range []int{0, 1, 5, 20} {
		b.Run(fmt.Sprintf("declared=%d", declared), func(b *testing.B) {
			r := newBenchStudies(b)
			role := r.role(b, declared)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				holder := r.figaro(b)
				b.StartTimer()
				r.cast(b, holder, role)
			}
		})
	}
}

func BenchmarkRoleStudiesSuccession(b *testing.B) {
	for _, declared := range []int{0, 5} {
		b.Run(fmt.Sprintf("declared=%d", declared), func(b *testing.B) {
			r := newBenchStudies(b)
			pred := r.figaro(b)
			role := r.role(b, declared)
			r.cast(b, pred, role)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				succ := r.figaro(b)
				b.StartTimer()
				if err := r.hs.h.castSuccessor(context.Background(), succ, role); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
