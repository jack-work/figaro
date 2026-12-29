package store

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/jack-work/figaro/figwal/xwal"
)

type Shape struct {
	StoreVersion int            `json:"store-version"`
	Channels     map[string]int `json:"channels"`
	Flat         bool           `json:"flat"`
}

type Plan struct {
	From, To Shape
	Steps    []string
	Rewrites []string
}

func (p Plan) Pending() bool { return len(p.Steps) > 0 }

var ErrFutureStore = errors.New("store written by a newer build")

func PlanSteps(root string) (Plan, error) {
	to := Shape{StoreVersion: storeVersion, Channels: map[string]int{}, Flat: true}
	for key, s := range channelSchemas {
		to.Channels[key] = s.version
	}
	if _, err := os.Stat(filepath.Join(root, "xwal.json")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Plan{From: to, To: to}, nil
		}
		return Plan{}, err
	}
	f, err := readSchema(root)
	if err != nil {
		return Plan{}, err
	}
	needFlat, err := xwal.NeedsFlatten(root)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{
		From: Shape{StoreVersion: f.StoreVersion, Channels: maps.Clone(f.Channels), Flat: !needFlat},
		To:   to,
	}
	if f.StoreVersion > storeVersion {
		return p, fmt.Errorf("%w: generation %d, this build understands %d", ErrFutureStore, f.StoreVersion, storeVersion)
	}
	for _, key := range slices.Sorted(maps.Keys(channelSchemas)) {
		if have := f.Channels[key]; have > channelSchemas[key].version {
			return p, fmt.Errorf("%w: channel %q is v%d, this build understands v%d",
				ErrFutureStore, strings.TrimSuffix(key, "/"), have, channelSchemas[key].version)
		}
	}
	if needFlat {
		p.Steps = append(p.Steps, "flatten")
	}
	gen := max(f.StoreVersion, 1)
	for _, m := range generationMigrations {
		if gen < m.to {
			p.Steps = append(p.Steps, fmt.Sprintf("generation %d", m.to))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(channelMigrations)) {
		for _, m := range channelMigrations[key] {
			if f.Channels[key] < m.to {
				p.Steps = append(p.Steps, fmt.Sprintf("%s v%d", strings.TrimSuffix(key, "/"), m.to))
				p.Rewrites = appendOnce(p.Rewrites, strings.TrimSuffix(key, "/"))
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(channelSchemas)) {
		want := channelSchemas[key]
		have, seen := f.Channels[key]
		if !seen || have >= want.version || want.class != classDerived {
			continue
		}
		p.Steps = append(p.Steps, fmt.Sprintf("%s v%d", strings.TrimSuffix(key, "/"), want.version))
		if derivedRepairs[key][want.version] != nil && have == want.version-1 {
			p.Rewrites = appendOnce(p.Rewrites, strings.TrimSuffix(key, "/"))
		}
	}
	if f.StoreVersion < runtimeNamesGeneration {
		p.Steps = append(p.Steps, "runtime-names")
	}
	if !f.applied(quotaMirrorName) {
		p.Steps = append(p.Steps, quotaMirrorName)
	}
	for _, m := range pendingFormMigrations(f) {
		p.Steps = append(p.Steps, m.Name)
	}
	if !f.LibrettosOut {
		p.Steps = append(p.Steps, "librettos-out")
	}
	if !f.Inherited {
		p.Steps = append(p.Steps, "inherited-watermarks")
	}
	return p, nil
}

func appendOnce(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

type CopyOptions struct {
	SegmentSize int
	AfterSteps  func(*XwalBackend) error
}

type CopyReport struct {
	Unclean      bool
	RuntimeNames RuntimeNamesReport
}

const CopyIsSyncedWhole = runtime.GOOS == "linux"

func MigrateCopy(copy, live string, opt CopyOptions) (rep CopyReport, err error) {
	b, err := runOpenSteps(copy, opt.SegmentSize, live)
	if err != nil {
		return rep, err
	}
	rep.Unclean = b.store.trunks.OpenedUnclean()
	rep.RuntimeNames = b.runtimeNames
	if opt.AfterSteps != nil {
		if err := opt.AfterSteps(b); err != nil {
			return rep, errors.Join(err, b.Close())
		}
	}
	if err := b.Close(); err != nil {
		return rep, err
	}
	if rep.Unclean {
		if err := xwal.MarkUnclean(copy); err != nil {
			return rep, err
		}
	}
	return rep, nil
}
