package xwal

import (
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func pctile(xs []time.Duration, p int) time.Duration {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[(len(s)-1)*p/100]
}

func BenchmarkForkTailWhileTheParentAppends(b *testing.B) {
	f, err := createTrunks(filepath.Join(b.TempDir(), "f"), trunksCfg())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { f.Close() })
	if err := f.CreateStump("s"); err != nil {
		b.Fatal(err)
	}
	trunk, err := f.SpawnUnderStump("s")
	if err != nil {
		b.Fatal(err)
	}
	for range 200 {
		if _, _, err := f.Append(trunk, 0, []byte(`"seed"`), nil); err != nil {
			b.Fatal(err)
		}
	}
	var mu sync.Mutex
	var appends, births, durable []time.Duration
	var readAt time.Time
	f.testBirthStep = func(step string) {
		switch step {
		case "read":
			readAt = time.Now()
		case "settled":
			mu.Lock()
			durable = append(durable, time.Since(readAt))
			mu.Unlock()
		}
	}
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			t0 := time.Now()
			if _, _, err := f.Append(trunk, 0, []byte(`"busy"`), nil); err != nil {
				return
			}
			mu.Lock()
			appends = append(appends, time.Since(t0))
			mu.Unlock()
			time.Sleep(2 * time.Millisecond)
		}
	}()
	b.ResetTimer()
	for range b.N {
		t0 := time.Now()
		if _, err := f.ForkTail(trunk); err != nil {
			b.Fatal(err)
		}
		births = append(births, time.Since(t0))
	}
	b.StopTimer()
	stop.Store(true)
	<-done
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	b.ReportMetric(ms(pctile(births, 50)), "fork-p50-ms")
	b.ReportMetric(ms(pctile(births, 95)), "fork-p95-ms")
	b.ReportMetric(ms(pctile(durable, 95)), "durable-p95-ms")
	b.ReportMetric(ms(pctile(appends, 95)), "append-p95-ms")
	b.ReportMetric(ms(slices.Max(append(appends, 0))), "append-max-ms")
}
