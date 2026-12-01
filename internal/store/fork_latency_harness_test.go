package store

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/stretchr/testify/require"
)

const (
	forkHarnessEnv   = "FIGARO_FORK_HARNESS"
	harnessNeighbors = 100
)

type latencies []time.Duration

func (l latencies) pct(p float64) time.Duration {
	if len(l) == 0 {
		return 0
	}
	s := append(latencies(nil), l...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(p * float64(len(s)-1))
	return s[i]
}

func (l latencies) row(name string) string {
	return fmt.Sprintf("%-34s n=%-4d p50=%-10s p95=%-10s max=%s", name, len(l), l.pct(.5).Round(10*time.Microsecond), l.pct(.95).Round(10*time.Microsecond), l.pct(1).Round(10*time.Microsecond))
}

func harnessRounds() int {
	if n, err := strconv.Atoi(os.Getenv(forkHarnessEnv)); err == nil && n > 1 {
		return n
	}
	return 40
}

func appendTurns(tb testing.TB, be *XwalBackend, id string, n, textBytes int) {
	tb.Helper()
	log, err := be.OpenFigIR(id)
	require.NoError(tb, err)
	body := strings.Repeat("x", textBytes)
	for i := 0; i < n; i++ {
		role := message.RoleInput
		if i%2 == 1 {
			role = message.RoleOutput
		}
		_, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role:    role,
			TurnID:  uint64(i/2 + 1),
			Content: []message.Content{{Type: message.ContentProse, Text: fmt.Sprintf("%d:%s", i, body)}},
		}})
		require.NoError(tb, err)
	}
}

func timeIt(fn func() error) (time.Duration, error) {
	start := time.Now()
	err := fn()
	return time.Since(start), err
}

// The fork latency harness for issue #213. It runs only when
// FIGARO_FORK_HARNESS is set (to the round count, or 1 for the default) and
// prints p50/p95 per fork kind; scripts/forkbench.sh runs it.
func TestForkLatencyHarness(t *testing.T) {
	if os.Getenv(forkHarnessEnv) == "" {
		t.Skip("set " + forkHarnessEnv + " to run the fork latency harness")
	}
	rounds := harnessRounds()
	var rows []string
	report := func(s string) { rows = append(rows, s); t.Log(s) }

	base := os.Getenv("FIGARO_FORK_HARNESS_DIR")
	for _, history := range []int{20, 4000} {
		dir, err := os.MkdirTemp(base, "forkharness-")
		require.NoError(t, err)
		t.Cleanup(func() { os.RemoveAll(dir) })
		be, err := NewXwalBackend(dir, 0)
		require.NoError(t, err)
		outfit, err := be.CreateOutfit("h", message.Patch{})
		require.NoError(t, err)
		parent, err := be.CreateConversation(outfit)
		require.NoError(t, err)
		appendTurns(t, be, parent, history, 2048)
		neighbors := make([]string, harnessNeighbors)
		for i := range neighbors {
			neighbors[i], err = be.CreateConversation(outfit)
			require.NoError(t, err)
			appendTurns(t, be, neighbors[i], 4, 256)
		}
		require.NoError(t, be.Close())
		unsynced := []byte(`{"role":"output","content":[{"type":"prose","text":"` + strings.Repeat("z", 256) + `"}]}`)
		dirty := func() {
			for _, n := range neighbors {
				_, err := be.store.trunks.Append(n, chanIR, 0, unsynced, nil)
				require.NoError(t, err)
			}
		}

		var cold latencies
		for i := 0; i < min(rounds, 10); i++ {
			be, err = NewXwalBackend(dir, 0)
			require.NoError(t, err)
			d, err := timeIt(func() error { _, _, err := be.ForkWith(parent, 0, birthPatch("h")); return err })
			require.NoError(t, err)
			cold = append(cold, d)
			require.NoError(t, be.Close())
		}
		report(cold.row(fmt.Sprintf("tail fork, cold parent, h=%d", history)))

		be, err = NewXwalBackend(dir, 0)
		require.NoError(t, err)
		var idle latencies
		for i := 0; i < rounds; i++ {
			dirty()
			d, err := timeIt(func() error { _, _, err := be.ForkWith(parent, 0, birthPatch("h")); return err })
			require.NoError(t, err)
			idle = append(idle, d)
		}
		report(idle.row(fmt.Sprintf("tail fork, idle parent, h=%d", history)))

		var interior latencies
		for i := 0; i < rounds; i++ {
			dirty()
			d, err := timeIt(func() error { _, _, err := be.ForkWith(parent, uint64(history/2), birthPatch("h")); return err })
			require.NoError(t, err)
			interior = append(interior, d)
		}
		report(interior.row(fmt.Sprintf("interior fork, h=%d", history)))

		formParent, _, err := be.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"harness"`)}, nil))
		require.NoError(t, err)
		var forms latencies
		for i := 0; i < rounds; i++ {
			dirty()
			patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{"harness.n": json.RawMessage(strconv.Itoa(i))}, nil)
			d, err := timeIt(func() error { _, _, err := be.CreateForm(formParent, patch); return err })
			require.NoError(t, err)
			forms = append(forms, d)
		}
		report(forms.row(fmt.Sprintf("form fork, h=%d", history)))

		var busy, appends latencies
		var mu sync.Mutex
		stop := make(chan struct{})
		var wg sync.WaitGroup
		var appended atomic.Int64
		wg.Add(1)
		go func() {
			defer wg.Done()
			log, err := be.OpenFigIR(parent)
			if err != nil {
				t.Error(err)
				return
			}
			body := strings.Repeat("y", 512)
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				d, err := timeIt(func() error {
					_, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{
						Role:    message.RoleOutput,
						TurnID:  uint64(history + i),
						Content: []message.Content{{Type: message.ContentProse, Text: body}},
					}})
					return err
				})
				if err != nil {
					t.Error(err)
					return
				}
				appended.Add(1)
				mu.Lock()
				appends = append(appends, d)
				mu.Unlock()
			}
		}()
		for appended.Load() < 5 {
			time.Sleep(time.Millisecond)
		}
		for i := 0; i < rounds; i++ {
			dirty()
			d, err := timeIt(func() error { _, _, err := be.ForkWith(parent, 0, birthPatch("h")); return err })
			require.NoError(t, err)
			busy = append(busy, d)
		}
		close(stop)
		wg.Wait()
		report(busy.row(fmt.Sprintf("tail fork, appending parent, h=%d", history)))
		report(appends.row(fmt.Sprintf("parent append during forks, h=%d", history)))
		require.NoError(t, be.Close())
	}
	if out := os.Getenv("FIGARO_FORK_HARNESS_OUT"); out != "" {
		require.NoError(t, os.WriteFile(out, []byte(strings.Join(rows, "\n")+"\n"), 0o644))
	}
}
