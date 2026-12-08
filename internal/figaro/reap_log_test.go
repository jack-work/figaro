package figaro_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/uiir"
)

type lockedBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuf) count(s string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), s)
}

func TestAReapThatKeepsFailingIsLoggedOnceUntilItsOutcomeChanges(t *testing.T) {
	var logs lockedBuf
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(was) })

	marker, _ := json.Marshal(figaro.UnreapedMarker("judge", "x", time.Now()))
	keys := map[string]json.RawMessage{
		"system.model":                  json.RawMessage(`"mock"`),
		"system.provider":               json.RawMessage(`"forging"`),
		"system.sandbox":                json.RawMessage(`"a"`),
		form.SandboxUnreapedOf("judge"): marker,
	}
	cb, _ := form.Open("")
	cb.Apply(form.Build(form.Snapshot{}, keys, nil))
	var tries atomic.Int32
	var down atomic.Bool
	down.Store(true)
	reaper := func(context.Context, string) (bool, error) {
		tries.Add(1)
		if down.Load() {
			return false, errors.New("box judge: connection refused")
		}
		return true, nil
	}
	var closed atomic.Int32
	box, _ := boxedTools(t, "a", &closed)
	be, id := store.NewTestAria(t, "d", message.Patch{})
	if _, err := be.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.SandboxUnreapedOf("judge"): marker}, nil)); err != nil {
		t.Fatal(err)
	}
	a := figaro.NewAgent(figaro.Config{Backend: be, Projector: uiir.New(nil), ID: id, Provider: &forgingProvider{}, Toolbox: box,
		ToolboxIn: func(context.Context, string) (figaro.Toolbox, error) { return box, nil }, ReapIn: reaper, Form: cb})
	defer a.Kill()
	ch, unsub := subscribeChan(a)
	defer unsub()
	turn := func() {
		t.Helper()
		before := tries.Load()
		submitPrompt(a, "go")
		waitTurnDone(t, ch)
		deadline := time.Now().Add(5 * time.Second)
		for tries.Load() == before {
			if time.Now().After(deadline) {
				t.Fatal("the round did not retry the box")
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for range 3 {
		turn()
	}
	if n := logs.count("not ended yet"); n != 1 {
		t.Fatalf("a reap failing the same way three times logged %d warnings, want 1:\n%s", n, logs.buf.String())
	}
	down.Store(false)
	turn()
	deadline := time.Now().Add(5 * time.Second)
	for a.Snapshot().Has(form.SandboxUnreapedOf("judge")) {
		if time.Now().After(deadline) {
			t.Fatal("a reap that succeeded left judge listed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
