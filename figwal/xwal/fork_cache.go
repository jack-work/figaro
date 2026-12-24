package xwal

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/jack-work/figaro/figwal/segment"
)

type forkCaches struct {
	mu    sync.Mutex
	nodes map[string][]string
}

func (c *forkCaches) add(key string, dirs []string) {
	if len(dirs) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodes == nil {
		c.nodes = map[string][]string{}
	}
	c.nodes[key] = append(c.nodes[key], dirs...)
}

func (c *forkCaches) peek(key string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.nodes[key])
}

func (c *forkCaches) take(keys ...string) map[string][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string][]string{}
	if keys == nil {
		out, c.nodes = c.nodes, nil
		return out
	}
	for _, k := range keys {
		if dirs, ok := c.nodes[k]; ok {
			out[k] = dirs
			delete(c.nodes, k)
		}
	}
	return out
}

func (t *Trunks) writeChannelForks(node string, bases map[string]uint64) (map[string]uint64, error) {
	written := map[string]uint64{}
	var dirs []string
	defer func() { t.forkCaches.add(node, dirs) }()
	for _, name := range slices.Sorted(maps.Keys(bases)) {
		base := bases[name]
		if name != t.main && base <= 1 {
			continue
		}
		dir := filepath.Join(t.root, name, fsName(node))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := writeForkCache(dir, base); err != nil {
			return nil, err
		}
		dirs = append(dirs, dir)
		written[name] = base
	}
	return written, nil
}

func (t *Trunks) syncBirthForks(key string) error {
	dirs := t.forkCaches.peek(key)
	var files []string
	var parents []string
	for _, dir := range dirs {
		files = append(files, filepath.Join(dir, ".fork"))
		parents = append(parents, dir, filepath.Dir(dir))
	}
	slices.Sort(parents)
	parents = slices.Compact(parents)
	var wg sync.WaitGroup
	errs := make([]error, len(files)+len(parents))
	for i, f := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = t.syncMarkerFile(f)
		}()
	}
	for i, d := range parents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[len(files)+i] = t.syncNodeDir(d)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("xwal: sync the fork markers of birth %q: %w", key, err)
	}
	t.forkCaches.take(key)
	return nil
}

func (t *Trunks) syncForkCaches(keys ...string) error {
	var errs []error
	for key, dirs := range t.forkCaches.take(keys...) {
		if keys == nil && t.commits.pending(key) {
			t.forkCaches.add(key, dirs)
			continue
		}
		var failed []string
		for _, dir := range dirs {
			err := syncForkCache(dir)
			if err == nil || errors.Is(err, fs.ErrNotExist) {
				continue
			}
			failed = append(failed, dir)
			errs = append(errs, fmt.Errorf("xwal: sync fork marker %s: %w", dir, err))
		}
		t.forkCaches.add(key, failed)
	}
	return errors.Join(errs...)
}

func (t *Trunks) repairForkMarkers() error {
	repaired := 0
	for key := range t.idx.All() {
		if key == "" {
			continue
		}
		t.cfg.stepped()
		m, found, err := readNodeMarker(t.irDir(key))
		if err != nil && namesAStump(key) {
			continue
		}
		if err != nil {
			nameUnread(t.irDir(key), err)
			t.idx.setUnread(key, err)
			continue
		}
		if !found {
			continue
		}
		n, err := t.repairForkMarkersOf(key, m)
		if err != nil {
			return err
		}
		repaired += n
	}
	if repaired > 0 {
		slog.Warn("xwal: fork markers rebuilt after an unclean shutdown", "count", repaired)
	}
	return nil
}

func (t *Trunks) repairForkMarkersOf(key string, m nodeMarker) (repaired int, err error) {
	var torn []string
	for _, ch := range slices.Sorted(maps.Keys(m.bases)) {
		if !forkMarkerWhole(t.channelDir(ch, key)) {
			torn = append(torn, ch)
		}
	}
	if len(torn) == 0 {
		return 0, nil
	}
	man, err := loadOrCreateManifest(t.root, t.cfg)
	if err != nil {
		return 0, err
	}
	codec, err := codecByName(man.Codec)
	if err != nil {
		return 0, err
	}
	for _, ch := range torn {
		base, err := restoreForkMarker(t.channelDir(ch, key), m.bases[ch], codec)
		if err != nil {
			return repaired, fmt.Errorf("xwal: repair fork marker of %q in %q: %w", key, ch, err)
		}
		repaired++
		slog.Warn("xwal: rebuilt a fork marker from its node's birth record", "node", key, "channel", ch, "recorded", m.bases[ch], "base", base)
	}
	return repaired, nil
}

func forkMarkerWhole(dir string) bool {
	if _, err := readForkBaseFile(dir); err != nil {
		return false
	}
	body, err := os.ReadFile(filepath.Join(dir, ".fork"))
	return err == nil && bytes.HasSuffix(body, []byte("\n"))
}

func (t *Trunks) codec() (segment.SegmentCodec, error) {
	man, err := readManifestFile(t.root)
	if err != nil {
		return nil, err
	}
	return codecByName(man.Codec)
}

func restoreForkMarker(dir string, recorded uint64, codec segment.SegmentCodec) (uint64, error) {
	base, err := baseForLostForkMarker(dir, recorded, codec)
	if err != nil {
		return 0, err
	}
	if err := mkdirAllSynced(dir); err != nil {
		return 0, err
	}
	return base, writeForkMarker(dir, base)
}

func baseForLostForkMarker(dir string, recorded uint64, codec segment.SegmentCodec) (uint64, error) {
	own, err := segmentBases(dir, codec)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	if len(own) > 0 && own[0] < recorded {
		return 1, nil
	}
	return recorded, nil
}
