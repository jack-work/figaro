package xwal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	birthAttempts   = 3
	birthDrainLimit = 100 * time.Millisecond
)

var errBirthRaced = errors.New("xwal: the fork's parent changed under it")

var discardGenerations sync.Map

func discardGeneration(dir string) *atomic.Uint64 {
	dir = filepath.Clean(dir)
	if v, ok := discardGenerations.Load(dir); ok {
		return v.(*atomic.Uint64)
	}
	v, _ := discardGenerations.LoadOrStore(dir, new(atomic.Uint64))
	return v.(*atomic.Uint64)
}

type forkBase struct {
	base uint64
	dir  string
	gen  uint64
}

type forkSnapshot struct {
	parent  string
	from    string
	kind    string
	bases   map[string]forkBase
	lineage *rootLineageState
	writing bool
	settled uint64
}

func plainBases(bases map[string]forkBase) map[string]uint64 {
	out := make(map[string]uint64, len(bases))
	for name, b := range bases {
		out[name] = b.base
	}
	return out
}

type birthInFlight struct {
	node  string
	bases map[string]uint64
}

func (t *Trunks) holdBirth(node string, bases map[string]uint64) func() {
	state := rootTopologyStateFor(t.registryRoot)
	b := &birthInFlight{node: node, bases: bases}
	state.mu.Lock()
	if state.inflight == nil {
		state.inflight = map[*birthInFlight]struct{}{}
	}
	state.inflight[b] = struct{}{}
	state.mu.Unlock()
	return func() {
		state.mu.Lock()
		delete(state.inflight, b)
		state.ready.Broadcast()
		state.mu.Unlock()
	}
}

func (t *Trunks) birthPinsOn(node, channel string) []uint64 {
	state := rootTopologyStateFor(t.registryRoot)
	state.mu.Lock()
	defer state.mu.Unlock()
	var pins []uint64
	for b := range state.inflight {
		if b.node != node {
			continue
		}
		if base := b.bases[channel]; base > 1 {
			pins = append(pins, base-1)
		}
	}
	return pins
}

func (t *Trunks) drainBirthsOn(nodes map[string]bool) bool {
	state := rootTopologyStateFor(t.registryRoot)
	deadline := time.Now().Add(birthDrainLimit)
	state.mu.Lock()
	defer state.mu.Unlock()
	for {
		busy := false
		for b := range state.inflight {
			if nodes[b.node] {
				busy = true
				break
			}
		}
		if !busy || !time.Now().Before(deadline) {
			return busy
		}
		state.mu.Unlock()
		time.Sleep(time.Millisecond)
		state.mu.Lock()
	}
}

func (t *Trunks) drainBirthsOfTrunk(trunk string) {
	nodes := map[string]bool{}
	for key, n := range t.idx.All() {
		if n.Trunk == trunk {
			nodes[key] = true
		}
	}
	if len(nodes) > 0 {
		t.drainBirthsOn(nodes)
	}
}

type birthPlan struct {
	parent    string
	at        uint64
	kind      string
	mintTrunk bool
	sc        spawnConfig
}

func (t *Trunks) bear(p birthPlan) (string, error) {
	id, _, err := t.bearNode(p)
	return id, err
}

func (t *Trunks) bearNode(p birthPlan) (string, string, error) {
	if t.sealed.Load() {
		return "", "", ErrClosed
	}
	if err := t.ensureCurrentTopology(); err != nil {
		return "", "", err
	}
	var err error
	for range birthAttempts {
		var id, node string
		id, node, err = t.bearOnce(p)
		if !errors.Is(err, errBirthRaced) {
			return id, node, err
		}
	}
	return "", "", err
}

func (t *Trunks) bearOnce(p birthPlan) (string, string, error) {
	snap, err := t.snapshotBases(p.parent, p.at)
	if err != nil {
		return "", "", err
	}
	release := t.holdBirth(p.parent, plainBases(snap.bases))
	defer release()
	t.cutMu.RUnlock()
	t.birthStep("read")

	child, err := t.mintNode()
	if err != nil {
		return "", "", err
	}
	published := false
	if p.sc.commitWithFirstSegment {
		t.commits.reserve(child)
		defer func() {
			if !published {
				t.commits.drop([]string{child})
			}
		}()
	}
	trunk := ""
	if p.mintTrunk {
		trunk = t.mintTrunk(p.kind)
	}
	if err := t.commitNodeDir(p.parent); err != nil {
		return "", "", err
	}
	written, err := t.writeChannelForks(child, plainBases(snap.bases))
	if err != nil {
		t.dropUnpublished(child, snap.bases)
		return "", "", err
	}
	snap.awaitWriteInFlight()
	if err := t.syncLoadedHead(p.parent); err != nil {
		t.dropUnpublished(child, snap.bases)
		return "", "", fmt.Errorf("xwal: refusing create, hot flush failing: %w", err)
	}
	t.birthStep("synced")
	t.mu.RLock()
	defer t.mu.RUnlock()
	if err := t.validateBirth(snap); err != nil {
		t.dropUnpublished(child, snap.bases)
		return "", "", err
	}
	t.birthStep("validated")
	if err := t.commitNode(child, nodeMarker{from: p.parent, kind: p.kind, trunk: trunk, bases: written}, p.sc); err != nil {
		t.dropUnpublished(child, snap.bases)
		return "", "", err
	}
	t.birthStep("marker")
	t.idx.SpawnFlat(p.parent, child, trunk, p.kind)
	published = true
	t.birthStep("published")
	if !p.mintTrunk {
		return child, child, nil
	}
	return trunk, child, nil
}

func (t *Trunks) snapshotBases(parent string, at uint64) (forkSnapshot, error) {
	t.cutMu.RLock()
	snap := forkSnapshot{parent: parent}
	if parent != "" {
		n := t.node(parent)
		if n == nil {
			t.cutMu.RUnlock()
			return snap, fmt.Errorf("%w %q", ErrUnknownTrunk, parent)
		}
		snap.from, snap.kind = n.From, n.Kind
		if n.Trunk != "" {
			snap.lineage = t.rootLineage(n.Trunk)
			snap.lineage.mu.Lock()
			snap.writing, snap.settled = snap.lineage.writing, snap.lineage.settled
			snap.lineage.mu.Unlock()
		}
	}
	bases, err := t.channelBases(parent, at)
	if err != nil {
		t.cutMu.RUnlock()
		return snap, err
	}
	snap.bases = bases
	return snap, nil
}

func (snap forkSnapshot) awaitWriteInFlight() {
	if !snap.writing {
		return
	}
	snap.lineage.mu.Lock()
	for snap.lineage.settled == snap.settled {
		snap.lineage.ready.Wait()
	}
	snap.lineage.mu.Unlock()
}

func (t *Trunks) validateBirth(snap forkSnapshot) error {
	if snap.parent != "" {
		n := t.node(snap.parent)
		if n == nil || t.isDead([]string{snap.parent}) {
			return fmt.Errorf("%w %q: removed while its fork was being born", ErrUnknownTrunk, snap.parent)
		}
		if n.From != snap.from || n.Kind != snap.kind {
			return errBirthRaced
		}
	}
	for _, b := range snap.bases {
		if b.dir != "" && discardGeneration(b.dir).Load() != b.gen {
			return errBirthRaced
		}
	}
	return nil
}

func (t *Trunks) dropUnpublished(child string, bases map[string]forkBase) {
	t.commits.drop([]string{child})
	for name := range bases {
		_ = os.RemoveAll(t.channelDir(name, child))
	}
	t.forkCaches.take(child)
}
