package xwal

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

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

type commitAttempt struct {
	done chan struct{}
	err  error
}

type pendingCommit struct {
	marker  nodeMarker
	tmp     string
	since   time.Time
	synced  bool
	renamed bool
	attempt *commitAttempt
}

type pendingCommits struct {
	mu    sync.Mutex
	nodes map[string]*pendingCommit
}

func (p *pendingCommits) reserve(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nodes == nil {
		p.nodes = map[string]*pendingCommit{}
	}
	p.nodes[key] = &pendingCommit{since: time.Now()}
}

func (p *pendingCommits) put(key, tmp string, m nodeMarker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nodes == nil {
		p.nodes = map[string]*pendingCommit{}
	}
	p.nodes[key] = &pendingCommit{marker: m, tmp: tmp, since: time.Now()}
}

func (p *pendingCommits) published() map[string]nodeMarker {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]nodeMarker{}
	for k, e := range p.nodes {
		if e.tmp != "" {
			out[k] = e.marker
		}
	}
	return out
}

func (p *pendingCommits) marker(key string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.nodes[key]
	if !ok || e.tmp == "" || e.synced || e.renamed {
		return "", false
	}
	return e.tmp, true
}

func (p *pendingCommits) markSynced(key, tmp string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.nodes[key]; ok && e.tmp == tmp {
		e.synced = true
	}
}

func (p *pendingCommits) state(e *pendingCommit) (synced, renamed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return e.synced, e.renamed
}

func (p *pendingCommits) set(e *pendingCommit, synced, renamed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e.synced, e.renamed = synced, renamed
}

func (p *pendingCommits) claim(key string) (e *pendingCommit, a *commitAttempt, owner, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok = p.nodes[key]
	if !ok || e.tmp == "" {
		return nil, nil, false, false
	}
	if e.attempt != nil {
		return e, e.attempt, false, true
	}
	e.attempt = &commitAttempt{done: make(chan struct{})}
	return e, e.attempt, true, true
}

func (p *pendingCommits) release(key string, e *pendingCommit, a *commitAttempt, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a.err = err
	e.attempt = nil
	if err == nil && p.nodes[key] == e {
		delete(p.nodes, key)
	}
	close(a.done)
}

func (p *pendingCommits) pending(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.nodes[key]
	return ok
}

func (p *pendingCommits) drop(keys []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range keys {
		delete(p.nodes, k)
	}
}

func (p *pendingCommits) keys(olderThan time.Duration) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	cutoff := time.Now().Add(-olderThan)
	out := make([]string, 0, len(p.nodes))
	for k, e := range p.nodes {
		if e.tmp != "" && (olderThan <= 0 || e.since.Before(cutoff)) {
			out = append(out, k)
		}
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
	_, ok := p.nodes[keyName(filepath.Base(dir))]
	return ok
}

func (t *Trunks) commitNode(key string, m nodeMarker, sc spawnConfig) error {
	if !sc.commitWithFirstSegment {
		return writeNodeMarker(t.irDir(key), m)
	}
	tmp, err := writeTempFile(t.irDir(key), nodeMarkerName, nodeMarkerBody(m))
	if err != nil {
		return err
	}
	t.commits.put(key, tmp, m)
	return nil
}

func (t *Trunks) syncMarkerFile(path string) error {
	if t.testSyncFile != nil {
		if err := t.testSyncFile(path); err != nil {
			return err
		}
	}
	return syncFile(path)
}

func (t *Trunks) syncBirthFiles(key, tmp string) error {
	files := []string{tmp}
	for _, dir := range t.forkCaches.peek(key) {
		files = append(files, filepath.Join(dir, ".fork"))
	}
	var wg sync.WaitGroup
	errs := make([]error, len(files))
	for i, f := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = t.syncMarkerFile(f)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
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
	if err := t.syncBirthFiles(key, tmp); err != nil {
		return err
	}
	t.commits.markSynced(key, tmp)
	return nil
}

func (t *Trunks) CommitBirth(trunk TrunkID) error {
	key, ok := t.idx.Head(trunk)
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	return t.commitNodeDir(key)
}

func (t *Trunks) commitOwned(key string) (bool, error) {
	e, a, owner, ok := t.commits.claim(key)
	if !ok {
		return false, nil
	}
	if !owner {
		<-a.done
		return true, a.err
	}
	err := t.commitPending(key, e)
	t.commits.release(key, e, a, err)
	return true, err
}

func (t *Trunks) commitPending(key string, e *pendingCommit) error {
	synced, renamed := t.commits.state(e)
	if !renamed {
		if !synced {
			if err := t.syncBirthFiles(key, e.tmp); err != nil {
				return err
			}
			t.commits.set(e, true, false)
		}
		t.birthStep("commit")
		if err := os.Rename(e.tmp, filepath.Join(t.irDir(key), nodeMarkerName)); err != nil {
			return err
		}
		t.commits.set(e, true, true)
	}
	channels, err := channelNames(t.root)
	if err != nil {
		return err
	}
	var dirs []string
	for _, ch := range channels {
		dir := t.channelDir(ch, key)
		if ch != t.main && !pathExists(dir) {
			continue
		}
		dirs = append(dirs, dir, filepath.Dir(dir))
	}
	var wg sync.WaitGroup
	errs := make([]error, len(dirs))
	for i, dir := range dirs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = t.syncNodeDir(dir)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	t.births.take(t.irDir(key))
	t.forkCaches.take(key)
	t.birthStep("committed")
	return nil
}

func (t *Trunks) commitNodeDir(key string) error {
	if key == "" {
		return nil
	}
	if owned, err := t.commitOwned(key); owned {
		return err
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

var abandonedBirth = time.Minute

func (t *Trunks) syncPendingBirths(olderThan time.Duration) error {
	var errs []error
	for _, key := range t.commits.keys(olderThan) {
		if _, err := t.commitOwned(key); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				t.commits.drop([]string{key})
				continue
			}
			errs = append(errs, fmt.Errorf("xwal: commit birth %s: %w", key, err))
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
	if t.testNodeDirErr != nil {
		if err := t.testNodeDirErr(dir); err != nil {
			return err
		}
	}
	return disk.SyncDir(dir)
}
