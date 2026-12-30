package provider

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

type warnings struct {
	slog.Handler
	said *[]string
}

func (w warnings) Enabled(context.Context, slog.Level) bool { return true }

func (w warnings) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn && strings.Contains(r.Message, "translator rows") {
		*w.said = append(*w.said, r.Message)
	}
	return nil
}

// The record a figaro is born with is not translated on append, so its first
// prompt waits for the catch-up, which writes both rows in order: nothing is
// repaired or said twice, and a fork keeps what it inherited. A missing row
// under others is still reported.
func TestAHealthyBirthIsNotReportedAsDamage(t *testing.T) {
	var said []string
	before := slog.Default()
	slog.SetDefault(slog.New(warnings{Handler: before.Handler(), said: &said}))
	defer slog.SetDefault(before)

	be := store.NewTestBackend(t)
	encoded := 0
	encode := func(m message.Message, _ form.Snapshot) ([]json.RawMessage, error) {
		encoded++
		raw, err := json.Marshal(m.Content)
		return []json.RawMessage{raw}, err
	}
	rowsOf := func(aria string) arialog.Log[[]json.RawMessage] {
		t.Helper()
		rows, err := be.OpenTranslator(aria, "anthropic")
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	be.AddTranslatorEncoders(NewOnAppend("anthropic", encode, func() string { return "f" },
		func(string) Form { return nil }, func(string) map[string]Form { return nil },
		func(aria string) (arialog.Log[[]json.RawMessage], error) { return be.OpenTranslator(aria, "anthropic") }))
	born := func(parent string) string {
		t.Helper()
		id, _, err := be.ForkWith(parent, 0, birthMark(t))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	turn := func(aria, prompt string) CatchUpStats {
		t.Helper()
		ir, err := be.OpenFigIR(aria)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ir.Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role: message.RoleInput, Content: []message.Content{message.TextContent(prompt)},
		}}); err != nil {
			t.Fatal(err)
		}
		stats, err := CatchUp(CatchUpConfig{Log: ir, Translator: rowsOf(aria), Fingerprint: "f", Provider: "anthropic", Encode: encode})
		if err != nil {
			t.Fatal(err)
		}
		return stats
	}
	rowsOf(born(""))

	parent := born("")
	if stats := turn(parent, "one"); stats.RepairedAt != 0 {
		t.Fatalf("the first turn repaired its rows at %d", stats.RepairedAt)
	}
	encoded = 0
	if turn(parent, "two"); encoded != 1 {
		t.Errorf("a prompt over whole rows is encoded %d times, want once, on append", encoded)
	}
	inherited := rowsOf(parent).Len()
	fork := born(parent)
	encoded = 0
	stats := turn(fork, "three")
	if stats.RepairedAt != 0 || encoded != 2 {
		t.Errorf("the fork's first turn repaired at %d and encoded %d, want no repair, its birth and its prompt", stats.RepairedAt, encoded)
	}
	if got := rowsOf(fork).Len(); got != inherited+2 {
		t.Errorf("the fork has %d rows, want the %d it inherited and 2 of its own", got, inherited)
	}
	if len(said) != 0 {
		t.Errorf("healthy births were reported: %q", said)
	}

	turn(fork, "four")
	rows := rowsOf(fork)
	all := rows.Read()
	own := all[inherited:]
	if err := rows.TruncateFrom(own[1].LT); err != nil {
		t.Fatal(err)
	}
	if _, err := rows.Append(arialog.Entry[[]json.RawMessage]{
		FigaroLT: own[2].FigaroLT, Payload: own[2].Payload, Fingerprint: "f", FigaroHash: own[2].FigaroHash,
	}); err != nil {
		t.Fatal(err)
	}
	turn(fork, "five")
	if len(said) != 1 {
		t.Errorf("a row missing under two others was reported %d times, want once: %q", len(said), said)
	}
}
