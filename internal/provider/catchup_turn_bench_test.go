package provider

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

type turnBench struct {
	b  *testing.B
	be *store.XwalBackend
}

func (t turnBench) born(parent string) string {
	t.b.Helper()
	id, _, err := t.be.ForkWith(parent, 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{"mark": json.RawMessage(`"m"`)}, nil))
	if err != nil {
		t.b.Fatal(err)
	}
	return id
}

func (t turnBench) config(aria string) CatchUpConfig {
	t.b.Helper()
	ir, err := t.be.OpenFigIR(aria)
	if err != nil {
		t.b.Fatal(err)
	}
	rows, err := t.be.OpenTranslator(aria, "anthropic")
	if err != nil {
		t.b.Fatal(err)
	}
	return CatchUpConfig{Log: ir, Translator: rows, Fingerprint: "f", Provider: "anthropic", Encode: encodeText}
}

func (t turnBench) says(aria string, n int) { t.b.Helper(); t.saysPadded(aria, n, 0) }

func (t turnBench) saysPadded(aria string, n, padding int) {
	t.b.Helper()
	cfg := t.config(aria)
	for i := range n {
		if _, err := cfg.Log.Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role: message.RoleInput, Content: []message.Content{message.TextContent("record " + strconv.Itoa(i) + strings.Repeat("x", padding))},
		}}); err != nil {
			t.b.Fatal(err)
		}
	}
	if _, err := CatchUp(cfg); err != nil {
		t.b.Fatal(err)
	}
}

func encodeText(m message.Message, _ form.Snapshot) ([]json.RawMessage, error) {
	raw, err := json.Marshal(m.Content)
	return []json.RawMessage{raw}, err
}

// BenchmarkHealthyTurn is the catch-up of a turn that has nothing to derive:
// what the check costs every request. Compare p50 and p999 with the release.
func BenchmarkHealthyTurn(b *testing.B) {
	for _, shape := range []struct {
		name  string
		build func(t turnBench) string
	}{
		{"records=1000", func(t turnBench) string { a := t.born(""); t.says(a, 1000); return a }},
		{"records=10000", func(t turnBench) string { a := t.born(""); t.says(a, 10_000); return a }},
		{"fork-of-10000", func(t turnBench) string {
			a := t.born("")
			t.says(a, 10_000)
			f := t.born(a)
			t.says(f, 1)
			return f
		}},
		{"fork-after-a-1MB-record", func(t turnBench) string {
			a := t.born("")
			t.says(a, 1000)
			t.saysPadded(a, 1, 1<<20)
			f := t.born(a)
			t.says(f, 1)
			return f
		}},
		{"depth=10", func(t turnBench) string {
			a := t.born("")
			t.says(a, 1000)
			for range 10 {
				a = t.born(a)
				t.says(a, 2)
			}
			return a
		}},
		{"parent-of-200-forks", func(t turnBench) string {
			a := t.born("")
			t.says(a, 1000)
			for range 200 {
				t.says(t.born(a), 1)
			}
			return a
		}},
	} {
		b.Run(shape.name, func(b *testing.B) {
			t := turnBench{b: b, be: store.NewTestBackend(b)}
			cfg := t.config(shape.build(t))
			took := make([]time.Duration, 0, b.N)
			b.ResetTimer()
			for range b.N {
				start := time.Now()
				stats, err := CatchUp(cfg)
				took = append(took, time.Since(start))
				if err != nil || stats.Visited != 0 {
					b.Fatalf("visited %d, err %v", stats.Visited, err)
				}
			}
			b.StopTimer()
			slices.Sort(took)
			b.ReportMetric(float64(took[len(took)/2].Nanoseconds()), "p50-ns")
			b.ReportMetric(float64(took[len(took)*999/1000].Nanoseconds()), "p999-ns")
		})
	}
}
