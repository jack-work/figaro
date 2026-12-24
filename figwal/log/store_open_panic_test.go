package log

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/figwal/segment"
)

type codecThatStops struct {
	segment.JSONLCodec
	ext func() string
}

func (c codecThatStops) FileExt() string { return c.ext() }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not in 10 s: %s", what)
		}
	}
}

func inTime[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("still waiting after 10 s: %s", what)
		panic("unreachable")
	}
}

func waitsOnAChannelIn(function string) bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	for _, g := range strings.Split(string(buf), "\n\n") {
		lines := strings.SplitN(g, "\n", 3)
		if len(lines) == 3 && strings.Contains(lines[0], "chan receive") && strings.Contains(lines[1], function+"(") {
			return true
		}
	}
	return false
}

// An open that panicked, with somebody above it who recovers, left its entry
// and its channel behind: every later open of the log waited for ever, and so
// did the Close of the store.
func TestAStoreOpenThatPanicsIsOverForEverybodyWhoWaits(t *testing.T) {
	for _, closing := range []string{"the store closes afterwards", "the store closes while the open still runs"} {
		t.Run(closing, func(t *testing.T) {
			early := strings.Contains(closing, "still runs")
			dir, store := t.TempDir(), NewStore()
			entered, goOn := make(chan struct{}), make(chan struct{})
			stops := codecThatStops{ext: func() string {
				close(entered)
				<-goOn
				panic("the open")
			}}
			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				_, _ = store.Open(dir, Options{Codec: stops})
			}()
			inTime(t, "the open begins", entered)

			second := make(chan error, 1)
			go func() {
				l, err := store.Open(dir, Options{Codec: segment.JSONLCodec{}})
				if l != nil {
					err = errors.New("a log came out of an open that panicked")
				}
				second <- err
			}()
			eventually(t, "a second opener waits for the first", func() bool { return waitsOnAChannelIn("log.(*Store).Open") })
			closed := make(chan error, 1)
			if early {
				go func() { closed <- store.Close() }()
				eventually(t, "the Close waits for the open", func() bool { return waitsOnAChannelIn("log.(*Store).Close") })
			}
			close(goOn)

			if got := inTime(t, "the panic reaches the opener", panicked); got != "the open" {
				t.Errorf("the opener recovered %v, want its own panic", got)
			}
			if err := inTime(t, "the second opener is told", second); !errors.Is(err, errOpenPanicked) {
				t.Errorf("the second opener got %v, want %v", err, errOpenPanicked)
			}
			store.mu.Lock()
			left := len(store.opening)
			store.mu.Unlock()
			if left != 0 {
				t.Errorf("%d opens are still written down", left)
			}
			if !early {
				l, err := store.Open(dir, Options{Codec: segment.JSONLCodec{}})
				if err != nil {
					t.Fatalf("the next open: %v", err)
				}
				if err := l.Write(1, []byte(`{"i":1}`)); err != nil {
					t.Fatalf("a write after the next open: %v", err)
				}
				go func() { closed <- store.Close() }()
			}
			if err := inTime(t, "the store closes", closed); err != nil {
				t.Errorf("closing the store: %v", err)
			}
		})
	}
}
