package xwal

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/jack-work/figaro/figwal/disk"
)

type SpawnOption func(*spawnConfig)

type spawnConfig struct {
	commitWithFirstSegment bool
}

func CommitWithFirstSegment() SpawnOption {
	return func(c *spawnConfig) { c.commitWithFirstSegment = true }
}

func spawnConfigOf(opts []SpawnOption) spawnConfig {
	var c spawnConfig
	for _, o := range opts {
		o(&c)
	}
	return c
}

type pendingBirths struct {
	mu   sync.Mutex
	dirs map[string]struct{}
}

func (p *pendingBirths) add(dir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dirs == nil {
		p.dirs = map[string]struct{}{}
	}
	p.dirs[filepath.Clean(dir)] = struct{}{}
}

func (p *pendingBirths) segmentSynced(dir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.dirs, filepath.Clean(dir))
}

func (p *pendingBirths) take(dir string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	dir = filepath.Clean(dir)
	_, pending := p.dirs[dir]
	delete(p.dirs, dir)
	return pending
}

func (p *pendingBirths) takeAll() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.dirs))
	for d := range p.dirs {
		out = append(out, d)
	}
	p.dirs = nil
	slices.Sort(out)
	return out
}

type pendingCommits struct {
	mu    sync.Mutex
	nodes map[string]string
}

func (p *pendingCommits) put(key, tmp string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nodes == nil {
		p.nodes = map[string]string{}
	}
	p.nodes[key] = tmp
}

func (p *pendingCommits) marker(key string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	tmp, ok := p.nodes[key]
	return tmp, ok
}

func (p *pendingCommits) take(key string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	tmp, ok := p.nodes[key]
	delete(p.nodes, key)
	return tmp, ok
}

func (p *pendingCommits) keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.nodes))
	for k := range p.nodes {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (p *pendingCommits) defers(dir string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.nodes) == 0 {
		return false
	}
	for key := range p.nodes {
		if filepath.Base(dir) == fsName(key) {
			return true
		}
	}
	return false
}

func (t *Trunks) commitNode(key string, m nodeMarker, sc spawnConfig) error {
	if !sc.commitWithFirstSegment {
		return writeNodeMarker(t.irDir(key), m)
	}
	tmp, err := writeTempFile(t.irDir(key), nodeMarkerName, nodeMarkerBody(m))
	if err != nil {
		return err
	}
	t.commits.put(key, tmp)
	return nil
}

func (t *Trunks) SyncBirthMarker(trunk TrunkID) error {
	key, ok := t.idx.Head(trunk)
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	tmp, ok := t.commits.marker(key)
	if !ok {
		return nil
	}
	return syncFile(tmp)
}

func (t *Trunks) CommitBirth(trunk TrunkID) error {
	key, ok := t.idx.Head(trunk)
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	return t.commitNodeDir(key)
}

func (t *Trunks) commitPending(key, tmp string) error {
	if err := syncFile(tmp); err != nil {
		t.commits.put(key, tmp)
		return err
	}
	t.birthStep("commit")
	if err := os.Rename(tmp, filepath.Join(t.irDir(key), nodeMarkerName)); err != nil {
		t.commits.put(key, tmp)
		return err
	}
	channels, err := channelNames(t.root)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	errs := make([]error, len(channels))
	for i, ch := range channels {
		dir := t.channelDir(ch, key)
		if ch != t.main && !pathExists(dir) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = t.syncNodeDir(dir)
		}()
	}
	wg.Wait()
	t.births.take(t.irDir(key))
	t.birthStep("committed")
	return errors.Join(errs...)
}

func (t *Trunks) commitNodeDir(key string) error {
	if key == "" {
		return nil
	}
	if tmp, ok := t.commits.take(key); ok {
		return t.commitPending(key, tmp)
	}
	dir := t.irDir(key)
	if !t.births.take(dir) {
		return nil
	}
	if err := t.syncNodeDir(dir); err != nil {
		t.births.add(dir)
		return err
	}
	return nil
}

func (t *Trunks) syncPendingBirths() error {
	var errs []error
	for _, key := range t.commits.keys() {
		if tmp, ok := t.commits.take(key); ok {
			if err := t.commitPending(key, tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("xwal: commit birth %s: %w", key, err))
			}
		}
	}
	for _, dir := range t.births.takeAll() {
		err := t.syncNodeDir(dir)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		t.births.add(dir)
		errs = append(errs, fmt.Errorf("xwal: sync node directory %s: %w", dir, err))
	}
	return errors.Join(errs...)
}

func (t *Trunks) syncNodeDir(dir string) error {
	if t.testSyncNodeDir != nil {
		t.testSyncNodeDir(dir)
	}
	return disk.SyncDir(dir)
}
