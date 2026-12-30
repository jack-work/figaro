package xwal

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/figwal/log"
)

type trunkStore struct {
	store     *log.Store
	heads     map[string]*hotHead
	refs      int
	retired   bool
	unflushed map[string]error
}

type hotHead struct {
	ready chan struct{}
	x     *XWAL
	err   error
	refs  int
}

var trunkRegistry = struct {
	sync.Mutex
	roots map[string]map[*Trunks]struct{}
}{roots: map[string]map[*Trunks]struct{}{}}

var errOpenHeads = errors.New("open head(s)")

var (
	errOpenPanicked  = errors.New("xwal: opening the node panicked")
	errFlushPanicked = errors.New("xwal: flushing the node panicked")
	errFlushCutShort = errors.New("xwal: the flush of another node of the store panicked first")
)

func (t *Trunks) openHeadRefs() int {
	t.hotMu.Lock()
	defer t.hotMu.Unlock()
	return t.openHeadRefsLocked()
}

func (t *Trunks) openHeadRefsLocked() int {
	refs := 0
	if t.hot != nil {
		refs += t.hot.refs
	}
	for h := range t.retired {
		refs += h.refs
	}
	return refs
}

func (t *Trunks) ensureNoOpenHeads() error {
	deadline := time.Now().Add(topologyWaitTimeout)
	for {
		refs := t.openHeadRefs()
		if refs == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("xwal: topology mutation timed out waiting for %d open head(s)", refs)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (t *Trunks) seal() {
	t.hotMu.Lock()
	t.sealed.Store(true)
	t.hotMu.Unlock()
}

func (t *Trunks) borrowHotToWrite(branch []string) (*XWAL, func() error, error) {
	x, release, h, err := t.borrowHotFrom(branch)
	if err != nil {
		return nil, nil, err
	}
	if t.testAppendBorrow != nil {
		t.testAppendBorrow()
	}
	return x, func() error {
		err := release()
		t.retireWhoOpenedBesideAWrite(h)
		return err
	}, nil
}

func (t *Trunks) retireWhoOpenedBesideAWrite(h *trunkStore) {
	t.hotMu.Lock()
	outlived := h.retired && t.hot != nil
	t.hotMu.Unlock()
	if outlived {
		t.retireHot()
	}
}

func (t *Trunks) borrowHotUntracked(branch []string) (*XWAL, func() error, error) {
	x, release, _, err := t.borrowHotFrom(branch)
	return x, release, err
}

func (t *Trunks) borrowHotFrom(branch []string) (*XWAL, func() error, *trunkStore, error) {
	key := strings.Join(branch, "\x00")
	if holder := rootFenceHolder(t.registryRoot, key); holder != nil && holder != t {
		if err := holder.retryFlush(key); err != nil {
			return nil, nil, nil, err
		}
	}
	h, head, creator, err := t.claimHead(key, branch)
	if err != nil {
		return nil, nil, nil, err
	}
	if creator {
		t.openHead(h, key, head, branch)
	} else {
		<-head.ready
	}
	if head.err != nil {
		_ = t.returnHead(h, head)
		return nil, nil, nil, head.err
	}

	var once sync.Once
	var releaseErr error
	release := func() error {
		once.Do(func() { releaseErr = t.returnHead(h, head) })
		return releaseErr
	}
	return head.x, release, h, nil
}

func (t *Trunks) claimHead(key string, branch []string) (h *trunkStore, head *hotHead, creator bool, err error) {
	t.hotMu.Lock()
	defer t.hotMu.Unlock()
	for {
		fence := t.fenceOverLocked(key)
		if fence == nil {
			break
		}
		t.hotMu.Unlock()
		<-fence
		t.hotMu.Lock()
	}
	if t.sealed.Load() {
		return nil, nil, false, ErrClosed
	}
	if t.isDead(branch) {
		return nil, nil, false, fmt.Errorf("%w: node %s is removed", ErrUnknownTrunk, key)
	}
	if err := t.unflushedLocked(key); err != nil {
		return nil, nil, false, err
	}
	h = t.hot
	if h == nil {
		h = &trunkStore{store: log.NewStore(), heads: map[string]*hotHead{}}
		t.hot = h
	}
	h.refs++
	head = h.heads[key]
	creator = head == nil
	if creator {
		head = &hotHead{ready: make(chan struct{})}
		h.heads[key] = head
	}
	head.refs++
	return h, head, creator, nil
}

func (t *Trunks) openHead(h *trunkStore, key string, head *hotHead, branch []string) {
	var x *XWAL
	err := errOpenPanicked
	defer func() {
		t.hotMu.Lock()
		head.x, head.err = x, err
		if err != nil && h.heads[key] == head {
			delete(h.heads, key)
		}
		close(head.ready)
		t.hotMu.Unlock()
		if err == errOpenPanicked {
			_ = t.returnHead(h, head)
		}
	}()
	x, err = open(t.root, t.cfg, h.store, branch...)
}

func (t *Trunks) returnHead(h *trunkStore, head *hotHead) error {
	t.hotMu.Lock()
	head.refs--
	t.hotMu.Unlock()
	return t.releaseHot(h)
}

// evictLineage unloads a trunk's hot head: buffered entries are flushed
// under the lineage lock, then the head and its channel snapshots are
// dropped. A head still borrowed is skipped. Reports whether the lineage is
// now unloaded.
func (t *Trunks) evictLineage(trunk string) (bool, error) {
	unlock := t.lockLineage(trunk)
	defer unlock()
	t.mu.RLock()
	headKey, ok := t.idx.Head(trunk)
	var branch []string
	if ok {
		branch = []string{headKey}
	}
	t.mu.RUnlock()
	if !ok {
		return true, nil
	}
	key := strings.Join(branch, "\x00")

	t.hotMu.Lock()
	h := t.hot
	if h == nil {
		t.hotMu.Unlock()
		return true, nil
	}
	head := h.heads[key]
	if head == nil {
		t.hotMu.Unlock()
		return true, nil
	}
	if head.refs != 0 || head.x == nil || head.err != nil {
		t.hotMu.Unlock()
		return false, nil
	}
	t.hotMu.Unlock()

	for _, name := range head.x.channels().order {
		l := head.x.channel(name).opened()
		if l == nil {
			continue
		}
		if err := l.Sync(); err != nil {
			return false, err
		}
	}

	t.hotMu.Lock()
	if t.hot != h || h.heads[key] != head || head.refs != 0 {
		t.hotMu.Unlock()
		return false, nil
	}
	delete(h.heads, key)
	inUse := map[string]bool{}
	for _, other := range h.heads {
		if other.x == nil {
			continue
		}
		for _, ch := range other.x.channels().byName {
			inUse[ch.dir] = true
		}
	}
	t.hotMu.Unlock()

	for _, name := range head.x.channels().order {
		ch := head.x.channel(name)
		if inUse[ch.dir] {
			continue
		}
		if err := h.store.Evict(ch.dir); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (t *Trunks) forgetLineageHead(trunk string) bool {
	t.mu.RLock()
	key, ok := t.idx.Head(trunk)
	t.mu.RUnlock()
	if !ok {
		return false
	}
	names, err := channelNames(t.root)
	if err != nil {
		return false
	}
	t.hotMu.Lock()
	for r := range t.retired {
		if head := r.heads[key]; head != nil && head.refs != 0 {
			t.hotMu.Unlock()
			return false
		}
	}
	h := t.hot
	if h == nil {
		t.hotMu.Unlock()
		return true
	}
	head := h.heads[key]
	if head != nil && head.refs != 0 {
		t.hotMu.Unlock()
		return false
	}
	h.refs++
	t.hotMu.Unlock()
	defer func() { _ = t.releaseHot(h) }()
	if head != nil {
		select {
		case <-head.ready:
		default:
			return false
		}
		if head.x != nil && head.err == nil {
			if err := t.syncHead(key, head.x); err != nil {
				return false
			}
		}
		t.hotMu.Lock()
		if h.heads[key] != head || head.refs != 0 {
			t.hotMu.Unlock()
			return false
		}
		delete(h.heads, key)
		t.hotMu.Unlock()
	}
	for _, ch := range names {
		dir := filepath.Join(t.root, ch, fsName(key))
		if !h.store.Holds(dir) {
			continue
		}
		if err := h.store.Forget(dir); err != nil {
			return false
		}
	}
	return true
}

func (t *Trunks) openHotTopology(key string) (*XWAL, error) {
	var branch []string
	if key != "" {
		branch = []string{key}
	}
	x, release, err := t.borrowHotUntracked(branch)
	if err != nil {
		return nil, err
	}
	view := x.sharedView(release, nil, t.retireRootHotPreservingValidation)
	view.afterRelease = t.finishCloseIfDrained
	return view, nil
}

func (t *Trunks) whenHeadsReturn(fn func()) {
	t.hotMu.Lock()
	t.drained = fn
	fn = t.takeDrainedLocked()
	t.hotMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (t *Trunks) takeDrainedLocked() func() {
	if t.drained == nil || t.openHeadRefsLocked() != 0 || rootBorrowsOf(t.registryRoot, t) != 0 {
		return nil
	}
	fn := t.drained
	t.drained = nil
	return fn
}

func (t *Trunks) finishCloseIfDrained() {
	t.hotMu.Lock()
	fn := t.takeDrainedLocked()
	t.hotMu.Unlock()
	if fn != nil {
		go fn()
	}
}

func (t *Trunks) releaseHot(h *trunkStore) error {
	if t.lastBorrowReturned(h) {
		return t.closeStore(h)
	}
	return nil
}

func (t *Trunks) lastBorrowReturned(h *trunkStore) (closes bool) {
	t.hotMu.Lock()
	defer t.hotMu.Unlock()
	h.refs--
	if fn := t.takeDrainedLocked(); fn != nil {
		go fn()
	}
	if h.retired {
		t.flushStoreLocked(h)
	}
	closes = h.retired && h.refs == 0 && len(h.unflushed) == 0
	if closes {
		delete(t.retired, h)
	}
	return closes
}

// closeStore is the close that flushes a store's buffered tail; every close of
// a hot or retired store goes through it.
func (t *Trunks) closeStore(h *trunkStore) error {
	if t.testStoreClose != nil {
		t.testStoreClose()
	}
	return h.store.Close()
}

func (t *Trunks) syncHot() error {
	t.hotMu.Lock()
	h := t.hot
	if h != nil {
		h.refs++
	}
	heads := map[string]*hotHead{}
	if h != nil {
		for key, head := range h.heads {
			heads[key] = head
			head.refs++
		}
	}
	t.hotMu.Unlock()
	if h == nil {
		return nil
	}
	var err error
	for key, head := range heads {
		select {
		case <-head.ready:
		default:
			continue
		}
		if head.x == nil || head.err != nil {
			continue
		}
		if ferr := t.syncHead(key, head.x); ferr != nil && err == nil {
			node := head.x.key
			if node == "" {
				node = "root"
			}
			err = fmt.Errorf("node %s: %w", node, ferr)
		}
	}
	t.hotMu.Lock()
	for _, head := range heads {
		head.refs--
	}
	t.hotMu.Unlock()
	if rerr := t.releaseHot(h); rerr != nil && err == nil {
		err = rerr
	}
	return err
}

// retireHot is the one place a hot store stops being hot, and every
// retirement path comes here. Before any other borrow can make a new store,
// the old store's buffered tail is on disk: closed now if nothing borrows it,
// synced now if something does.
// retireHot is the one place a hot store stops being hot, and every
// retirement path comes here. Before any other borrow can make a new store,
// the old store's buffered tail is on disk: every loaded head is synced, and
// the store closed if nothing borrows it. A head whose sync fails keeps the
// store retired and open, and its node refuses new heads until a retry
// flushes it.
func (t *Trunks) retireHot() {
	t.hotMu.Lock()
	defer t.hotMu.Unlock()
	h := t.hot
	t.hot = nil
	if h == nil {
		return
	}
	h.retired = true
	if t.retired == nil {
		t.retired = map[*trunkStore]struct{}{}
	}
	t.retired[h] = struct{}{}
	t.flushStoreLocked(h)
	if h.refs == 0 && len(h.unflushed) == 0 {
		delete(t.retired, h)
		if err := t.closeStore(h); err != nil {
			slog.Warn("xwal: closing a retired hot store", "err", err)
		}
	}
}

func (t *Trunks) syncLoadedHeads(keys []string) error {
	t.hotMu.Lock()
	h := t.hot
	if h == nil {
		t.hotMu.Unlock()
		return nil
	}
	var heads []*hotHead
	var names []string
	for _, key := range keys {
		if head := h.heads[key]; head != nil {
			head.refs++
			heads = append(heads, head)
			names = append(names, key)
		}
	}
	h.refs++
	t.hotMu.Unlock()
	defer func() {
		t.hotMu.Lock()
		for _, head := range heads {
			head.refs--
		}
		t.hotMu.Unlock()
		_ = t.releaseHot(h)
	}()
	for i, head := range heads {
		<-head.ready
		if head.x == nil || head.err != nil {
			continue
		}
		if err := t.syncHead(names[i], head.x); err != nil {
			return fmt.Errorf("node %s: %w", names[i], err)
		}
	}
	return nil
}

func (t *Trunks) syncHead(key string, x *XWAL) error {
	if t.testHeadSync != nil {
		if err := t.testHeadSync(key); err != nil {
			return err
		}
	}
	return x.syncCoherent()
}

func (t *Trunks) flushStoreLocked(h *trunkStore, asked ...string) {
	flushed := map[*hotHead]bool{}
	var flushing *hotHead
	finished := false
	defer func() {
		if finished {
			return
		}
		for key, head := range h.heads {
			if head == flushing {
				t.refuseUntilFlushedLocked(h, key, errFlushPanicked)
			} else if _, marked := h.unflushed[key]; !marked && head.loaded() && !flushed[head] {
				t.refuseUntilFlushedLocked(h, key, errFlushCutShort)
			}
		}
	}()
	readByAsked := func(key string) bool {
		return len(asked) > 0 && t.descendsFrom(asked[0], key)
	}
	for _, first := range []bool{true, false} {
		for key, head := range h.heads {
			if !head.loaded() || readByAsked(key) != first {
				continue
			}
			if !first && h.unflushed[key] == errFlushPanicked {
				continue
			}
			flushing = head
			err := t.syncHead(key, head.x)
			if err == nil {
				err = head.x.syncAll()
			}
			flushing = nil
			if err != nil {
				slog.Error("xwal: a retired hot store's tail could not be flushed; its node refuses new heads until it is", "node", head.x.key, "err", err)
				t.refuseUntilFlushedLocked(h, key, err)
				continue
			}
			flushed[head] = true
			t.clearRefusalLocked(h, key)
		}
	}
	finished = true
}

func (head *hotHead) loaded() bool {
	select {
	case <-head.ready:
		return head.x != nil && head.err == nil
	default:
		return false
	}
}

func (t *Trunks) refuseUntilFlushedLocked(h *trunkStore, key string, err error) {
	if h.unflushed == nil {
		h.unflushed = map[string]error{}
	}
	h.unflushed[key] = err
	t.fenceRoot(key, true)
}

func (t *Trunks) clearRefusalLocked(h *trunkStore, key string) {
	if _, was := h.unflushed[key]; was {
		delete(h.unflushed, key)
		t.fenceRoot(key, false)
	}
}

// unflushedLocked retries the flush of any retired store still holding an
// unflushed tail of key or of a node above it, whose log key is read through,
// and reports the error if one remains. A store that is flushed and unborrowed
// is closed here.
func (t *Trunks) unflushedLocked(key string) error {
	defer func() {
		for h := range t.retired {
			if _, held := h.unflushed[key]; held {
				return
			}
		}
		t.fenceRoot(key, false)
	}()
	for h := range t.retired {
		if _, err := t.unflushedAboveLocked(h, key); err == nil {
			continue
		}
		t.flushStoreLocked(h, key)
		if node, err := t.unflushedAboveLocked(h, key); err != nil {
			return fmt.Errorf("xwal: node %s holds entries a retired store could not flush: %w", node, err)
		}
		if len(h.unflushed) == 0 && h.refs == 0 {
			delete(t.retired, h)
			if err := t.closeStore(h); err != nil {
				slog.Warn("xwal: closing a retired hot store", "err", err)
			}
		}
	}
	return nil
}

func (t *Trunks) unflushedAboveLocked(h *trunkStore, key string) (string, error) {
	for node, err := range h.unflushed {
		if t.descendsFrom(key, node) {
			return node, err
		}
	}
	return "", nil
}

func (t *Trunks) register() error {
	if t.registryRoot == "" {
		root, err := canonicalRoot(t.root)
		if err != nil {
			return err
		}
		t.registryRoot = root
	}
	trunkRegistry.Lock()
	peers := trunkRegistry.roots[t.registryRoot]
	if peers == nil {
		peers = map[*Trunks]struct{}{}
		trunkRegistry.roots[t.registryRoot] = peers
	}
	peers[t] = struct{}{}
	trunkRegistry.Unlock()
	t.rootEpoch.Store(rootTopologyEpoch(t.registryRoot))
	return nil
}

// retireRootHot drops the root topology head: every flat fork opens it to
// read the parent's channel tails, and it belongs to no trunk, so lineage
// eviction can never reach it.
func (t *Trunks) retireRootHot() {
	invalidateRootTopologyValidation(t.registryRoot)
	retireTrunkStores(t.root)
}

func (t *Trunks) retireRootHotPreservingValidation() {
	retireTrunkStores(t.root)
}

func retireTrunkStores(root string) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return
	}
	registryRoot := abs
	trunkRegistry.Lock()
	peers := make([]*Trunks, 0, len(trunkRegistry.roots[registryRoot]))
	for peer := range trunkRegistry.roots[registryRoot] {
		peers = append(peers, peer)
	}
	trunkRegistry.Unlock()
	if len(peers) == 0 {
		return
	}
	for _, peer := range peers {
		peer.retireHot()
	}
}

func (t *Trunks) descendsFrom(key, node string) bool {
	if key == node {
		return true
	}
	if t.cfg.ParentOf == nil || key == "" || strings.Contains(key, "\x00") {
		return false
	}
	for hops, k := t.idx.Len(), t.cfg.ParentOf(key); k != "" && hops >= 0; k, hops = t.cfg.ParentOf(k), hops-1 {
		if k == node {
			return true
		}
	}
	return false
}

func (t *Trunks) fenceOverLocked(key string) chan struct{} {
	for node, fence := range t.fences {
		if t.descendsFrom(key, node) {
			return fence
		}
	}
	return nil
}

func (t *Trunks) fenceAlongLocked(node string) chan struct{} {
	for other, fence := range t.fences {
		if t.descendsFrom(node, other) || t.descendsFrom(other, node) {
			return fence
		}
	}
	return nil
}

func (t *Trunks) busyReadersOfLocked(node string) int {
	refs := 0
	stores := make([]*trunkStore, 0, 1+len(t.retired))
	if t.hot != nil {
		stores = append(stores, t.hot)
	}
	for h := range t.retired {
		stores = append(stores, h)
	}
	for _, h := range stores {
		for key, head := range h.heads {
			if t.descendsFrom(key, node) {
				refs += head.refs
			}
		}
	}
	return refs
}

// fenceNode stops new borrows of a node and of every node that reads it as
// its flat parent, waits for the borrows already out to return, and unloads
// those heads with their buffers flushed. Heads of unrelated arias are left
// alone: a cut in one aria's channel never waits on another aria's reads.
func (t *Trunks) fenceNode(node string) (func(), error) {
	t.hotMu.Lock()
	for {
		fence := t.fenceAlongLocked(node)
		if fence == nil {
			break
		}
		t.hotMu.Unlock()
		<-fence
		t.hotMu.Lock()
	}
	if t.fences == nil {
		t.fences = map[string]chan struct{}{}
	}
	fence := make(chan struct{})
	t.fences[node] = fence
	t.hotMu.Unlock()
	release := func() {
		t.hotMu.Lock()
		if t.fences[node] == fence {
			delete(t.fences, node)
		}
		t.hotMu.Unlock()
		close(fence)
	}
	handedOver := false
	defer func() {
		if !handedOver {
			release()
		}
	}()

	deadline := time.Now().Add(topologyWaitTimeout)
	for {
		t.hotMu.Lock()
		refs := t.busyReadersOfLocked(node)
		t.hotMu.Unlock()
		if refs == 0 {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("xwal: channel cut timed out waiting for %d open head(s) on node %s", refs, node)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := t.unloadReadersOf(node); err != nil {
		return nil, err
	}
	handedOver = true
	return release, nil
}

func (t *Trunks) unloadReadersOf(node string) error {
	dirs := map[*hotHead][]string{}
	for _, head := range t.loadedReadersOf(node) {
		for _, name := range head.x.channels().order {
			ch := head.x.channel(name)
			dirs[head] = append(dirs[head], ch.dir)
			if l := ch.opened(); l != nil {
				if err := l.Sync(); err != nil {
					return err
				}
			}
		}
	}
	h, dropped := t.dropReadersOf(node)
	for _, head := range dropped {
		for _, dir := range dirs[head] {
			if err := h.store.Evict(dir); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *Trunks) loadedReadersOf(node string) []*hotHead {
	t.hotMu.Lock()
	defer t.hotMu.Unlock()
	stores := make([]*trunkStore, 0, 1+len(t.retired))
	if t.hot != nil {
		stores = append(stores, t.hot)
	}
	for h := range t.retired {
		stores = append(stores, h)
	}
	var loaded []*hotHead
	for _, h := range stores {
		for key, head := range h.heads {
			if t.descendsFrom(key, node) && head.x != nil && head.err == nil {
				loaded = append(loaded, head)
			}
		}
	}
	return loaded
}

func (t *Trunks) dropReadersOf(node string) (h *trunkStore, dropped []*hotHead) {
	t.hotMu.Lock()
	defer t.hotMu.Unlock()
	h = t.hot
	if h == nil {
		return nil, nil
	}
	for key, head := range h.heads {
		if t.descendsFrom(key, node) {
			delete(h.heads, key)
			dropped = append(dropped, head)
		}
	}
	return h, dropped
}

// cutChannel runs a destructive channel edit on a trunk's head node with only
// that node and its readers fenced: the lineage lock keeps writers out, the
// fence keeps readers out, and every cached handle on the node is gone before
// the private open edits the files.
func (t *Trunks) cutChannel(trunk, channel string, edit func(*XWAL) error) error {
	unlockLineage := t.lockLineage(trunk)
	defer unlockLineage()
	return t.cutChannelLocked(trunk, channel, edit)
}

func (t *Trunks) cutChannelLocked(trunk, channel string, edit func(*XWAL) error) error {
	t.mu.RLock()
	node, err := t.headKey(trunk)
	t.mu.RUnlock()
	if err != nil {
		return err
	}
	endCut, err := t.beginCut(node)
	if err != nil {
		return err
	}
	defer endCut()
	release, err := t.fenceNode(node)
	if err != nil {
		return err
	}
	defer release()
	x, err := Open(t.root, t.cfg, node)
	if err != nil {
		return err
	}
	x.retire = func() {}
	if ch := x.channel(channel); ch != nil {
		t.hotMu.Lock()
		stores := make([]*trunkStore, 0, 1+len(t.retired))
		if t.hot != nil {
			stores = append(stores, t.hot)
		}
		for h := range t.retired {
			stores = append(stores, h)
		}
		t.hotMu.Unlock()
		for _, h := range stores {
			if err := h.store.Forget(ch.dir); err != nil {
				_ = x.Close()
				return err
			}
		}
	}
	editErr := edit(x)
	if cerr := x.Close(); editErr == nil {
		editErr = cerr
	}
	return editErr
}

// fenceRoot records, for every Trunks on the root, that this one holds the
// node's tail unflushed; a peer's borrow of the node asks this one to retry.
func (t *Trunks) fenceRoot(key string, on bool) {
	state := rootTopologyStateFor(t.registryRoot)
	state.mu.Lock()
	defer state.mu.Unlock()
	if on {
		if state.unflushed == nil {
			state.unflushed = map[string]*Trunks{}
		}
		state.unflushed[key] = t
		return
	}
	if state.unflushed[key] == t {
		delete(state.unflushed, key)
	}
}

func rootFenceHolder(root, key string) *Trunks {
	state := rootTopologyStateFor(root)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.unflushed[key]
}

func (t *Trunks) retryFlush(key string) error {
	t.hotMu.Lock()
	defer t.hotMu.Unlock()
	return t.unflushedLocked(key)
}
