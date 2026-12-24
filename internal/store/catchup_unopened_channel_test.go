package store

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/disk"
	"github.com/jack-work/figaro/internal/provider"
)

// A channel that does not open is not called damaged: calling it that would
// clear rows nobody has looked at. The turn fails on it, and its files stay.
// The next turn tries again: once the channel opens, that turn is whole.
func TestAChannelThatDoesNotOpenFailsTheTurnAndKeepsItsRows(t *testing.T) {
	be, _, child := translatedForkPair(t)
	dir := be.root
	turn := func(be *XwalBackend) (provider.CatchUpStats, error) {
		t.Helper()
		ir, err := be.OpenFigIR(child)
		if err != nil {
			t.Fatal(err)
		}
		return provider.CatchUp(provider.CatchUpConfig{
			Log: ir, Translator: newXwalLog[[]json.RawMessage](be.store, child, transChannel("anthropic"), false),
			Provider: "anthropic", Fingerprint: "f",
			Encode: func(message.Message, form.Snapshot) ([]json.RawMessage, error) {
				return []json.RawMessage{json.RawMessage(`{}`)}, nil
			},
		})
	}
	if _, err := turn(be); err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	channel := filepath.Join(dir, transChannel("anthropic"))
	nodes, err := os.ReadDir(channel)
	if err != nil {
		t.Fatal(err)
	}
	var broken []string
	for _, n := range nodes {
		if n.IsDir() {
			broken = append(broken, filepath.Join(channel, n.Name(), disk.ForkPendingName))
		}
	}
	for _, path := range broken {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := func() map[string]string {
		out := map[string]string{}
		err := filepath.WalkDir(channel, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(path)
			out[path] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := files()

	cold, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cold.Close() })
	rows := newXwalLog[[]json.RawMessage](cold.store, child, transChannel("anthropic"), false)
	if _, err := rows.Extent(); err == nil {
		t.Error("a channel that does not open says how many rows it holds")
	}
	if _, err := turn(cold); err == nil {
		t.Error("the turn went on over a channel that does not open")
	}
	if _, cleared, err := provider.ClearStaleTranslationCache(rows, "another model"); err == nil || cleared {
		t.Errorf("a model switch over a channel that does not open: cleared %v, %v; want an error and no clear", cleared, err)
	}
	if after := files(); !maps.Equal(before, after) {
		t.Errorf("the channel's files changed: %d before, %d after", len(before), len(after))
	}

	for _, path := range broken {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		delete(before, path)
	}
	stats, err := turn(cold)
	if err != nil {
		t.Fatalf("the turn after the channel opens again: %v", err)
	}
	if stats.RepairedAt != 0 || stats.Encoded != 0 {
		t.Errorf("that turn repaired at %d and encoded %d, want nothing to do", stats.RepairedAt, stats.Encoded)
	}
	if after := files(); !maps.Equal(before, after) {
		t.Error("that turn changed the channel's files")
	}
	if _, cleared, err := provider.ClearStaleTranslationCache(rows, "another model"); err != nil || !cleared {
		t.Errorf("the model switch once the channel opens: cleared %v, %v; want it cleared", cleared, err)
	}
}
