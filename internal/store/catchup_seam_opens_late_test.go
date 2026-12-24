package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
)

type seamFixture struct {
	t  *testing.T
	be *XwalBackend
}

func (f seamFixture) ir(aria string) *xwalLog[message.Message] {
	return newXwalLog[message.Message](f.be.store, aria, chanIR, true)
}

func (f seamFixture) rows(aria string) *xwalLog[[]json.RawMessage] {
	return newXwalLog[[]json.RawMessage](f.be.store, aria, transChannel("anthropic"), false)
}

func (f seamFixture) says(aria string, n int) {
	f.t.Helper()
	for i := range n {
		if _, err := f.ir(aria).Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role: message.RoleInput, Content: []message.Content{message.TextContent(fmt.Sprintf("record %d", i))},
		}}); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f seamFixture) turn(aria string) (provider.CatchUpStats, error) {
	return provider.CatchUp(provider.CatchUpConfig{
		Log: f.ir(aria), Translator: f.rows(aria), Provider: "anthropic", Fingerprint: "f",
		Encode: func(m message.Message, _ form.Snapshot) ([]json.RawMessage, error) {
			raw, err := json.Marshal(m.Content)
			return []json.RawMessage{raw}, err
		},
	})
}

func (f seamFixture) wholeTurn(aria string, encoded int, when string) {
	f.t.Helper()
	if stats, err := f.turn(aria); err != nil || stats.RepairedAt != 0 || encoded >= 0 && stats.Encoded != encoded {
		f.t.Fatalf("%s: encoded %d, repaired at %d, %v; want %d encoded and no repair", when, stats.Encoded, stats.RepairedAt, err, encoded)
	}
}

// The last inherited position lies in a sealed segment of the parent, and that
// segment does not open for a moment. No later turn may suffer for it, and a
// turn that needs no such row of the figaro's own log does not suffer at all.
func TestASeamInASealedSegmentThatOpensLate(t *testing.T) {
	for _, tc := range []struct {
		channel string
		goesOut bool
	}{{transChannel("anthropic"), false}, {chanIR, true}} {
		t.Run(filepath.Base(tc.channel), func(t *testing.T) {
			dir := t.TempDir()
			open := func() seamFixture {
				t.Helper()
				be, err := NewXwalBackend(dir, 512)
				if err != nil {
					t.Fatal(err)
				}
				return seamFixture{t: t, be: be}
			}
			f := open()
			parent, _, err := f.be.ForkWith("", 0, birth("p"))
			if err != nil {
				t.Fatal(err)
			}
			f.says(parent, 12)
			f.wholeTurn(parent, -1, "the parent's first turn")
			fork, _, err := f.be.ForkWith(parent, 0, birth("c"))
			if err != nil {
				t.Fatal(err)
			}
			f.says(fork, 3)
			f.wholeTurn(fork, -1, "the fork's first turn")
			f.says(parent, 12)
			f.wholeTurn(parent, 12, "the parent goes on")
			if err := f.be.Close(); err != nil {
				t.Fatal(err)
			}

			f = open()
			t.Cleanup(func() { _ = f.be.Close() })
			f.says(fork, 1)
			var seam uint64
			if err := f.ir(fork).openOnce(func(xw *xwal.XWAL) error {
				seam, _ = xw.ChannelForkBase(tc.channel)
				_ = xw.OpenChannel(tc.channel)
				return nil
			}); err != nil || seam < 2 {
				t.Fatalf("the fork's base in %s is %d, %v", tc.channel, seam, err)
			}
			segment := sealedSegmentHolding(t, f.be, parent, tc.channel, seam-1)
			away := segment + ".away"
			if err := os.Rename(segment, away); err != nil {
				t.Fatal(err)
			}
			stats, err := f.turn(fork)
			if stats.RepairedAt != 0 {
				t.Errorf("the turn repaired at %d over a segment that did not open", stats.RepairedAt)
			}
			if tc.goesOut && err != nil {
				t.Errorf("the turn fails for a row it does not need: %v", err)
			}
			if !tc.goesOut && err == nil {
				t.Error("the turn did not meet the segment that does not open")
			}
			if tc.goesOut {
				if page, _ := f.ir(fork).ReadPage(seam-1, 0, 1); len(page) == 1 && page[0].LT == seam-1 {
					t.Error("the segment was open all along")
				}
			}
			if err := os.Rename(away, segment); err != nil {
				t.Fatal(err)
			}
			f.says(fork, 1)
			f.wholeTurn(fork, map[bool]int{true: 1, false: 2}[tc.goesOut], "the turn after the segment opens again")
		})
	}
}

func sealedSegmentHolding(t *testing.T, be *XwalBackend, aria, channel string, idx uint64) string {
	t.Helper()
	node, ok := be.store.trunks.HeadNode(aria)
	if !ok {
		t.Fatalf("no node for %s", aria)
	}
	dir := filepath.Join(be.root, channel, node)
	names, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var holding string
	for i, name := range names {
		var base uint64
		if _, err := fmt.Sscanf(filepath.Base(name), "%d.jsonl", &base); err != nil {
			t.Fatal(err)
		}
		if base <= idx && base > 1 && i < len(names)-1 {
			holding = name
		}
	}
	if holding == "" {
		t.Fatalf("position %d of %s lies in no sealed segment past the first: %d segments", idx, channel, len(names))
	}
	return holding
}
