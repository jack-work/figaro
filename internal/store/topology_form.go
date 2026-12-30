package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync/atomic"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/topo"
)

const topologyStump = "@topology"

type stumpFormLog struct {
	store *XwalStore
	stump string
}

func (l *stumpFormLog) AppendPatch(payload []byte) (uint64, error) {
	x, err := l.store.trunks.StumpHead(l.stump)
	if err != nil {
		return 0, err
	}
	defer x.Close()
	return x.Append(chanForm, 0, payload, nil)
}

func (l *stumpFormLog) SyncThrough(index uint64) error {
	x, err := l.store.trunks.StumpHead(l.stump)
	if err != nil {
		return err
	}
	defer x.Close()
	return x.SyncChannelThrough(chanForm, index)
}

func (l *stumpFormLog) DiscardFrom(index uint64) error {
	x, err := l.store.trunks.StumpHead(l.stump)
	if err != nil {
		return err
	}
	defer x.Close()
	return x.DiscardFrom(chanForm, index)
}

func (l *stumpFormLog) RangePatches(from, upTo uint64, fn func(uint64, []byte) error) error {
	x, err := l.store.trunks.StumpHead(l.stump)
	if err != nil {
		return err
	}
	defer x.Close()
	first, last, err := x.ChannelBounds(chanForm)
	if err != nil {
		return err
	}
	if first == 0 && last > 0 {
		first = 1
	}
	if from > first {
		first = from
	}
	if upTo > 0 && upTo < last {
		last = upTo
	}
	for lt := first; lt >= 1 && lt <= last; lt++ {
		rec, err := x.ReadAt(chanForm, lt)
		if err != nil {
			return err
		}
		if err := fn(lt, rec.Payload); err != nil {
			return err
		}
	}
	return nil
}

type TopologyTree struct {
	form *Form
	topo topo.Topology

	stored func() *topologySnapshot
	drawn  atomic.Pointer[drawnEdges]
	held   atomic.Pointer[drawnIndex]
}

type drawnEdges struct {
	version uint64
	under   map[string]string
}

func (t *TopologyTree) edges() *drawnEdges {
	snap, version := t.form.Snapshot()
	if drawn := t.drawn.Load(); drawn != nil && drawn.version == version {
		return drawn
	}
	drawn := &drawnEdges{version: version, under: edgesOf(snap)}
	t.drawn.Store(drawn)
	return drawn
}

type drawnIndex struct {
	edges  *drawnEdges
	stored *topologySnapshot

	children   map[string][]string
	normalized bool
}

func (t *TopologyTree) index() *drawnIndex {
	stored := t.stored()
	edges := t.edges()
	if held := t.held.Load(); held != nil && held.edges == edges && held.stored == stored {
		return held
	}
	d := &drawnIndex{edges: edges, stored: stored, normalized: true}
	d.children = topo.ChildIndex(t.topo, t.parentVia(edges.under))
	for id := range edges.under {
		if !t.freeOfAncestry(id) {
			d.normalized = false
			break
		}
	}
	t.held.Store(d)
	return d
}

func OpenTopologyTree(s *XwalStore, dir string) (*TopologyTree, error) {
	if err := s.ensureTopologyStump(); err != nil {
		return nil, err
	}
	f, err := OpenForm(&stumpFormLog{store: s, stump: topologyStump})
	if err != nil {
		return nil, fmt.Errorf("the drawn tree in %s cannot be read: %w", filepath.Join(s.root, chanForm, topologyStump), err)
	}
	t := &TopologyTree{form: f, topo: s.TopologyAdjacency(), stored: s.topologySnapshot}
	if err := t.migrate(filepath.Join(dir, "trunks.json")); err != nil {
		return nil, err
	}
	return t, nil
}

func (s *XwalStore) ensureTopologyStump() error { return s.ensureStump(topologyStump) }

func (s *XwalStore) ensureStump(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.trunks.Stumps() {
		if st.Name == name {
			return nil
		}
	}
	if err := s.trunks.CreateStump(name); err != nil {
		return fmt.Errorf("xwal store: create stump %q: %w", name, err)
	}
	return nil
}

func (t *TopologyTree) migrate(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var s struct {
		Version int               `json:"version"`
		Parent  map[string]string `json:"parent,omitempty"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("topology: parse %s: %w", path, err)
	}
	if len(s.Parent) > 0 && len(t.Edges()) == 0 {
		set := make(map[string]json.RawMessage, len(s.Parent))
		for id, parent := range s.Parent {
			raw, err := json.Marshal(parent)
			if err != nil {
				return err
			}
			set[id] = raw
		}
		if _, _, err := t.form.ApplyEffectPrivileged(form.Build(form.Snapshot{}, set, nil), 0); err != nil {
			return fmt.Errorf("topology: migrate %s: %w", path, err)
		}
	}
	return os.Rename(path, path+".migrated")
}

func (t *TopologyTree) Close() { t.form.Close() }

func (t *TopologyTree) Edges() map[string]string {
	return t.edges().under
}

func edgesOf(snap form.Snapshot) map[string]string {
	out := map[string]string{}
	for k := range snap.All() {
		if v := snap.Lookup(k); v != nil && *v != "" {
			out[k] = *v
		}
	}
	return out
}

func (t *TopologyTree) Prune(judge func(edges map[string]string) []topo.Stale, dryRun bool) ([]topo.Stale, uint64, error) {
	snap, version := t.form.Snapshot()
	stale := judge(edgesOf(snap))
	if dryRun || len(stale) == 0 {
		return stale, version, nil
	}
	ticket, err := t.form.submit(&formWrite{priv: true, decide: func(now, _ form.Snapshot) (form.Patch, form.Patch, error) {
		stale = judge(edgesOf(now))
		remove := make([]string, len(stale))
		for i, st := range stale {
			remove[i] = st.ID
		}
		return form.Build(now, nil, remove), form.Patch{}, nil
	}})
	if err != nil {
		return nil, version, err
	}
	landed, _, err := t.form.Await(context.Background(), ticket)
	if err != nil {
		return nil, version, err
	}
	return stale, landed, nil
}

func (t *TopologyTree) Rev() uint64 { return t.form.Read().Version }

func (t *TopologyTree) Parent(id string) (string, bool) {
	snap, _ := t.form.Snapshot()
	if v := snap.Lookup(id); v != nil && *v != "" {
		return *v, true
	}
	return t.topo.From(id)
}

func (t *TopologyTree) parentVia(over map[string]string) func(string) (string, bool) {
	return func(id string) (string, bool) {
		if p, ok := over[id]; ok {
			return p, true
		}
		return t.topo.From(id)
	}
}

func (t *TopologyTree) Children(id string) []string {
	return slices.Clone(t.index().children[id])
}

func (t *TopologyTree) DeleteSet(id string) []string {
	return topo.DescendantClosure(t.index().children, id)
}

func (t *TopologyTree) Normalized() bool {
	return t.index().normalized
}

func (t *TopologyTree) freeOfAncestry(id string) bool {
	up, ok := t.topo.From(id)
	if !ok || up == "" {
		return true
	}
	over, ok := t.topo.From(up)
	return ok && over == ""
}

func (t *TopologyTree) Overridden() []string {
	over := t.Edges()
	out := make([]string, 0, len(over))
	for id := range over {
		if t.freeOfAncestry(id) {
			continue
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

type edgeIntent struct {
	set    map[string]json.RawMessage
	remove []string
}

func newEdgeIntent() *edgeIntent {
	return &edgeIntent{set: map[string]json.RawMessage{}}
}

func (t *TopologyTree) Write(set map[string]string, remove []string) error {
	return t.WriteOn(set, remove, nil, nil)
}

func (t *TopologyTree) WriteOn(set map[string]string, remove []string, on *uint64, ask func() error) error {
	patch := newEdgeIntent()
	for id, parent := range set {
		raw, err := json.Marshal(parent)
		if err != nil {
			return err
		}
		patch.set[id] = raw
	}
	patch.remove = append(patch.remove, remove...)
	return t.applyOn(patch, on, ask)
}

func (t *TopologyTree) Forget(ids ...string) error {
	gone := make(map[string]bool, len(ids))
	for _, id := range ids {
		gone[id] = true
	}
	var remove []string
	for id, up := range t.Edges() {
		if gone[id] || gone[up] {
			remove = append(remove, id)
		}
	}
	if len(remove) == 0 {
		return nil
	}
	sort.Strings(remove)
	return t.apply(&edgeIntent{remove: remove})
}

func (t *TopologyTree) apply(in *edgeIntent) error { return t.applyOn(in, nil, nil) }

func (t *TopologyTree) applyOn(in *edgeIntent, on *uint64, ask func() error) error {
	base, _ := t.form.Snapshot()
	w := &formWrite{patch: form.Build(base, in.set, in.remove), priv: true}
	if on != nil {
		w.ifVersion = *on
	}
	w.decide = func(now, _ form.Snapshot) (form.Patch, form.Patch, error) {
		if on != nil && *on == 0 && len(edgesOf(now)) > 0 {
			return form.Patch{}, form.Patch{}, fmt.Errorf("%w: edges came to an empty tree", ErrFormMoved)
		}
		if ask == nil {
			return form.Patch{}, form.Patch{}, nil
		}
		return form.Patch{}, form.Patch{}, ask()
	}
	ticket, err := t.form.submit(w)
	if err != nil {
		return err
	}
	_, _, err = t.form.Await(context.Background(), ticket)
	return err
}

var _ topo.Tree = (*TopologyTree)(nil)
