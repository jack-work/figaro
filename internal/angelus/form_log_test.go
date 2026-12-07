package angelus

import (
	"testing"
	"time"
)

func TestFormLogSinceTakesATimeASpanOrDays(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"":                     {},
		"2026-12-01T00:00:00Z": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		"6h":                   now.Add(-6 * time.Hour),
		"30d":                  now.Add(-30 * 24 * time.Hour),
	} {
		got, err := ParseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Fatalf("ParseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"yesterday", "-3d", "3.5d"} {
		if _, err := ParseSince(bad, now); err == nil {
			t.Fatalf("ParseSince(%q) accepted", bad)
		}
	}
}
