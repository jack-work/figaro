package migration

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const KeepPrev = 14 * 24 * time.Hour

func Prune(ctx context.Context, state string, now time.Time) error {
	d := dirs{state}
	if ok, err := exists(d.prev()); err != nil {
		return err
	} else if ok {
		at, stamped := retiredAt(d.prev())
		switch {
		case !stamped:
			if err := stampRetired(d, now); err != nil {
				return err
			}
		case now.Sub(at) > KeepPrev:
			if err := retire(d, now); err != nil {
				return err
			}
			slog.Info("arias.prev retired", "kept_since", at)
		}
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), dropPrefix) {
			continue
		}
		start := time.Now()
		if err := removeTree(ctx, filepath.Join(state, e.Name()), func(int64) {}); err != nil {
			return err
		}
		slog.Info("retired store removed", "dir", e.Name(), "ms", time.Since(start).Milliseconds())
	}
	return nil
}
