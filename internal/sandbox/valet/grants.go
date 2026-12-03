package valet

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const DefaultMaxGrant = 7 * 24 * time.Hour

type Grant struct {
	Figaro  string    `json:"figaro"`
	Path    string    `json:"path"`
	Mode    string    `json:"mode"`
	Expires time.Time `json:"expires"`
}

func (g Grant) Write() bool { return g.Mode == "rw" }

func StateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "figaro-valet")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "figaro-valet")
}

func Overlaps(path string, guarded []string) (string, bool) {
	for _, g := range guarded {
		if g != "" && (within(path, g) || within(g, path)) {
			return g, true
		}
	}
	return "", false
}

func CanonicalOrClean(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if c, err := filepath.EvalSymlinks(abs); err == nil {
		return c, nil
	}
	return abs, nil
}

func Canonical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func within(path, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func ParseDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	var mult time.Duration
	switch {
	case strings.HasSuffix(s, "d"):
		mult = 24 * time.Hour
	case strings.HasSuffix(s, "w"):
		mult = 7 * 24 * time.Hour
	}
	if mult > 0 {
		n, err := strconv.ParseFloat(strings.TrimSpace(s[:len(s)-1]), 64)
		if err != nil {
			return 0, fmt.Errorf("duration %q: %w", raw, err)
		}
		return time.Duration(n * float64(mult)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("duration %q: %w", raw, err)
	}
	return d, nil
}
