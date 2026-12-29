package store

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestTheEndOfAnAgeIsNotMovedByUse(t *testing.T) {
	var fixture struct {
		Default string `json:"default_keepalive"`
		Cases   []struct {
			Name      string `json:"name"`
			TTL       string `json:"ttl"`
			TTLMax    string `json:"ttl_max"`
			Keepalive string `json:"keepalive"`
			UsedAt    string `json:"used_at"`
			ReapsAt   string `json:"reaps_at"`
		} `json:"cases"`
	}
	raw, err := os.ReadFile("testdata/reaps_at.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	span := func(text string) time.Duration {
		d, err := ParseTTL(text)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	def := span(fixture.Default)
	const born = int64(1_000_000)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			change, _ := lifetimeFrom("x", func(key string) (string, bool) {
				text := map[string]string{SystemTTLKey: c.TTL, SystemTTLMaxKey: c.TTLMax, SystemKeepaliveKey: c.Keepalive}[key]
				return text, text != ""
			})
			meta := &AriaMeta{CreatedAtMS: born}
			change.applyTo(meta, born)
			if c.UsedAt != "" {
				meta.LastAccessMS = born + span(c.UsedAt).Milliseconds()
			}
			want := born + span(c.ReapsAt).Milliseconds()
			entry, ok := ttlEntryOf("x", meta)
			if !ok {
				t.Fatal("no lifetime was read")
			}
			if got := entry.ReapsAt(def, born); got != want {
				t.Fatalf("it is reaped %s after its birth, want %s", time.Duration(got-born)*time.Millisecond, c.ReapsAt)
			}
			if use := meta.LastAccessMS; use > 0 && want > entry.DeadlineMS {
				if !KeptAlive(meta, def, use, want-1) || KeptAlive(meta, def, use, want) {
					t.Fatalf("its use holds it to another moment than %s", c.ReapsAt)
				}
			}
		})
	}
}
