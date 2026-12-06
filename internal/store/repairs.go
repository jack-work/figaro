package store

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jack-work/figaro/figwal/xwal"
)

type repair struct {
	name string
	run  func(root string) (fixed int, err error)
}

var repairs = []repair{
	{name: "stamped-own-logs", run: unstampOwnLogs},
}

func unstampOwnLogs(root string) (int, error) {
	fixed, err := xwal.StampedOwnLogs(root, true)
	return len(fixed), err
}

type RepairReport struct {
	Name   string
	Fixed  int
	Millis int64
}

// RunRepairs runs, in place, each registered repair the sidecar does not
// record. A repair yields a shape every build reads, so it needs no copy; an
// older build's open drops the record, and the repair then runs again.
func RunRepairs(root string, progress func(int64)) ([]RepairReport, error) {
	if _, err := os.Stat(filepath.Join(root, "xwal.json")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if need, err := xwal.NeedsFlatten(root); err != nil || need {
		return nil, err
	}
	f, err := readSchema(root)
	if err != nil {
		return nil, err
	}
	var out []RepairReport
	for _, r := range repairs {
		if slices.Contains(f.Repairs, r.name) {
			continue
		}
		start := time.Now()
		fixed, err := r.run(root)
		if err != nil {
			return out, fmt.Errorf("store %s: repair %s: %w", root, r.name, err)
		}
		if progress != nil {
			progress(int64(max(fixed, 1)))
		}
		if f, err = readSchema(root); err != nil {
			return out, err
		}
		f.Repairs = append(f.Repairs, r.name)
		if err := writeSchema(root, f); err != nil {
			return out, err
		}
		rep := RepairReport{Name: r.name, Fixed: fixed, Millis: time.Since(start).Milliseconds()}
		slog.Info("store repaired", "root", root, "repair", r.name, "fixed", fixed, "ms", rep.Millis)
		out = append(out, rep)
	}
	return out, nil
}
