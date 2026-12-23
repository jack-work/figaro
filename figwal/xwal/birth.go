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

const birthAttempts = 3

var birthDrainLimit = 100 * time.Millisecond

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
	parent string
	from   string
	kind   string
	bases  map[string]forkBase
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

func (t *Trunks) holdBirth(node string) (*birthInFlight, func()) {
	state := rootTopologyStateFor(t.registryRoot)
	b := &birthInFlight{node: node}
	state.mu.Lock()
	for state.cutsInFlight[node] > 0 {
		state.ready.Wait()
	}
	if state.inflight == nil {
		state.inflight = map[*birthInFlight]struct{}{}
	}
	state.inflight[b] = struct{}{}
	state.mu.Unlock()
	return b, func() {
		state.mu.Lock()
		delete(state.inflight, b)
		state.ready.Broadcast()
		state.mu.Unlock()
	}
}

func (t *Trunks) setBirthBases(b *birthInFlight, bases map[string]uint64) {
	state := rootTopologyStateFor(t.registryRoot)
	state.mu.Lock()
	b.bases = bases
	state.mu.Unlock()
}

func (t *Trunks) beginSegmentCut(nodes ...string) func() {
	state := rootTopologyStateFor(t.registryRoot)
	state.mu.Lock()
	if state.cutsInFlight == nil {
		state.cutsInFlight = map[string]int{}
	}
	for _, n := range nodes {
		state.cutsInFlight[n]++
	}
	state.mu.Unlock()
	return func() {
		state.mu.Lock()
		for _, n := range nodes {
			if state.cutsInFlight[n]--; state.cutsInFlight[n] == 0 {
				delete(state.cutsInFlight, n)
			}
		}
		state.ready.Broadcast()
		state.mu.Unlock()
	}
}

func (t *Trunks) birthPinsOn(node, channel string) (pins []uint64, reading bool) {
	t.inspectBirths()
	state := rootTopologyStateFor(t.registryRoot)
	state.mu.Lock()
	defer state.mu.Unlock()
	for b := range state.inflight {
		if b.node != node {
			continue
		}
		if b.bases == nil {
			reading = true
			continue
		}
		if base := b.bases[channel]; base > 1 {
			pins = append(pins, base-1)
		}
	}
	return pins, reading
}

func (t *Trunks) drainBirthsOn(nodes map[string]bool) bool {
	t.inspectBirths()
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
	inflight, release := t.holdBirth(p.parent)
	defer release()
	t.birthStep("registered")
	snap, err := t.snapshotBases(p.parent, p.at)
	if err != nil {
		return "", "", err
	}
	t.setBirthBases(inflight, plainBases(snap.bases))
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
	if !p.sc.commitWithFirstSegment {
		if err := t.syncBirthForks(child); err != nil {
			t.dropUnpublished(child, snap.bases)
			return "", "", err
		}
	}
	t.birthStep("written")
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
	snap := forkSnapshot{parent: parent}
	if parent != "" {
		n := t.node(parent)
		if n == nil {
			return snap, fmt.Errorf("%w %q", ErrUnknownTrunk, parent)
		}
		snap.from, snap.kind = n.From, n.Kind
	}
	bases, err := t.channelBases(parent, at)
	if err != nil {
		return snap, err
	}
	snap.bases = bases
	return snap, nil
}

func (t *Trunks) validateBirth(snap forkSnapshot) error {
	if snap.parent != "" {
		n := t.node(snap.parent)
		if n == nil || t.isDead([]string{snap.parent}) {
			return fmt.Errorf("%w %q: removed while its fork was being born", ErrUnknownTrunk, snap.parent)
		}
		if err := t.refuseBarred(n.Trunk); err != nil {
			return err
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
	for name := range bases {
		_ = os.RemoveAll(t.channelDir(name, child))
	}
	t.forkCaches.take(child)
}
