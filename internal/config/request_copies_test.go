package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRequestCopiesAreDroppedAfterSevenDaysUnlessTheStoreSectionSaysOtherwise(t *testing.T) {
	for toml, want := range map[string]time.Duration{
		"":                                    7 * 24 * time.Hour,
		"[store]\nrequest_copies_days = 2\n":  48 * time.Hour,
		"[store]\nrequest_copies_days = 0\n":  0,
		"[store]\nrequest_copies_days = -1\n": 0,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		l, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.RequestCopiesIdle(); got != want {
			t.Errorf("%q: %v, want %v", toml, got, want)
		}
	}
}
