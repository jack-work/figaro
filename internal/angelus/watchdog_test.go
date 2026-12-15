//go:build unix

package angelus

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/sdnotify"
	"github.com/jack-work/figaro/internal/store"
)

func notifyListener(t *testing.T) (*sdnotify.Notifier, <-chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "wd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "notify")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs := make(chan string, 1024)
	go func() {
		buf := make([]byte, 512)
		for {
			n, err := ln.Read(buf)
			if err != nil {
				return
			}
			msgs <- string(buf[:n])
		}
	}()
	env := map[string]string{"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "1000000"}
	return sdnotify.Take(func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil }, os.Getpid()), msgs
}

func pingsWithin(msgs <-chan string, d time.Duration) int {
	n := 0
	deadline := time.After(d)
	for {
		select {
		case m := <-msgs:
			if m == "WATCHDOG=1" {
				n++
			}
		case <-deadline:
			return n
		}
	}
}

// A ticker goroutine keeps ticking through a deadlocked registry, so the
// watchdog's keep-alive is earned by a status call over the real endpoint, which
// crosses accept, admission, the handler chain and the registry lock.
func TestAWedgedRegistryStopsTheWatchdogWithinTwoProbes(t *testing.T) {
	dir, err := os.MkdirTemp("", "wdr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	a := New(Config{Backend: store.NewTestBackend(t), RuntimeDir: dir})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Handlers = NewHandlers(ServerConfig{Angelus: a, Config: &config.Loaded{}, Ctx: ctx}).Map
	go a.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for a.AnswersStatus(ctx) != nil {
		if time.Now().After(deadline) {
			t.Fatal("the endpoint never answered status")
		}
		time.Sleep(10 * time.Millisecond)
	}

	n, msgs := notifyListener(t)
	const every, timeout = 50 * time.Millisecond, 100 * time.Millisecond
	w := &sdnotify.Watchdog{Notifier: n, Every: every, Timeout: timeout, Probe: a.AnswersStatus}
	go w.Run(ctx)
	if pingsWithin(msgs, time.Second) == 0 {
		t.Fatal("a healthy daemon sent no keep-alive")
	}

	a.Registry.mu.Lock()
	pingsWithin(msgs, 2*every+timeout)
	if late := pingsWithin(msgs, 8*every); late > 0 {
		a.Registry.mu.Unlock()
		t.Fatalf("%d keep-alives with the registry lock held past two probes", late)
	}
	a.Registry.mu.Unlock()

	if pingsWithin(msgs, time.Second) == 0 {
		t.Fatal("no keep-alive once the registry was released")
	}
}
