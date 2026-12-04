package xwal

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type latencies struct {
	mu sync.Mutex
	d  []time.Duration
}

func (l *latencies) add(d time.Duration) {
	l.mu.Lock()
	l.d = append(l.d, d)
	l.mu.Unlock()
}

func (l *latencies) quantile(q float64) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.d) == 0 {
		return 0
	}
	s := slices.Clone(l.d)
	slices.Sort(s)
	return s[min(len(s)-1, int(q*float64(len(s))))]
}

// seedPurgeStore builds idle conversations plus doomed parents, each with one
// survivor forked from it after some history: a purge of a parent detaches
// its survivor first, as the reclaimer's removeLeaf does.
func seedPurgeStore(b *testing.B, dir string, idle, doomed, history int) (*Trunks, []TrunkID, []TrunkID, []TrunkID) {
	b.Helper()
	f, err := createTrunks(dir, mapTrunksCfg())
	if err != nil {
		b.Fatal(err)
	}
	var idleIDs []TrunkID
	for range idle {
		id, err := f.SpawnUnderRoot()
		if err != nil {
			b.Fatal(err)
		}
		idleIDs = append(idleIDs, id)
	}
	var parents, survivors []TrunkID
	for range doomed {
		p, err := f.SpawnUnderRoot()
		if err != nil {
			b.Fatal(err)
		}
		for i := range history {
			if _, _, err := f.Append(p, 0, fmt.Appendf(nil, `"p%d"`, i), nil); err != nil {
				b.Fatal(err)
			}
		}
		c, err := f.ForkTail(p)
		if err != nil {
			b.Fatal(err)
		}
		parents, survivors = append(parents, p), append(survivors, c)
	}
	return f, idleIDs, parents, survivors
}

// BenchmarkAPurgeSweepUnderReads purges doomed parents one at a time, as the
// reclaimer does, while readers walk the index and a writer forks: it reports
// the readers' and births' tail latency during the sweep.
func BenchmarkAPurgeSweepUnderReads(b *testing.B) {
	for _, idle := range []int{2000, 6000} {
		b.Run(fmt.Sprintf("nodes=%d", idle), func(b *testing.B) {
			var reads, births latencies
			var sweep time.Duration
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				f, idleIDs, parents, survivors := seedPurgeStore(b, filepath.Join(b.TempDir(), "f"), idle, 20, 50)
				stop := make(chan struct{})
				var wg sync.WaitGroup
				var readCount atomic.Int64
				for r := range 8 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						rng := rand.New(rand.NewSource(int64(r)))
						for {
							select {
							case <-stop:
								return
							default:
							}
							id := idleIDs[rng.Intn(len(idleIDs))]
							t0 := time.Now()
							f.LightInfo(id)
							f.IsStump(f.head(id))
							reads.add(time.Since(t0))
							readCount.Add(1)
						}
					}()
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stop:
							return
						case <-time.After(2 * time.Millisecond):
						}
						t0 := time.Now()
						if _, err := f.ForkTail(idleIDs[0]); err != nil {
							b.Error(err)
							return
						}
						births.add(time.Since(t0))
					}
				}()
				b.StartTimer()
				t0 := time.Now()
				for k, p := range parents {
					if err := f.Detach(f.head(survivors[k])); err != nil {
						b.Fatal(err)
					}
					if err := f.Remove(p, false); err != nil {
						b.Fatal(err)
					}
				}
				sweep += time.Since(t0)
				b.StopTimer()
				close(stop)
				wg.Wait()
				if err := f.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(sweep.Milliseconds())/float64(b.N), "sweep-ms")
			b.ReportMetric(float64(reads.quantile(0.99).Microseconds()), "read-p99-us")
			b.ReportMetric(float64(reads.quantile(1).Microseconds()), "read-max-us")
			b.ReportMetric(float64(births.quantile(0.99).Microseconds()), "birth-p99-us")
			b.ReportMetric(float64(births.quantile(1).Microseconds()), "birth-max-us")
		})
	}
}
