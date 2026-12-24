package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/hierarchy"
)

type edgeWriter interface {
	Write(set map[string]string, remove []string) error
}

type hierarchyEngine struct {
	b     *XwalBackend
	epoch string
}

func (b *XwalBackend) HierarchyEngine() hierarchy.Engine {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return &hierarchyEngine{b: b, epoch: hex.EncodeToString(raw[:])}
}

func (e *hierarchyEngine) Draws() bool {
	_, ok := e.s().tree.(edgeWriter)
	return ok
}

func (e *hierarchyEngine) s() *XwalStore { return e.b.store }

func (e *hierarchyEngine) Version() hierarchy.Version {
	v := hierarchy.Version{Epoch: e.epoch}
	s := e.s()
	s.mu.RLock()
	v.Stored = s.trunks.Version()
	s.mu.RUnlock()
	if s.tree != nil {
		v.Drawn = s.tree.Rev()
	}
	return v
}

func (e *hierarchyEngine) Node(id string) (hierarchy.Node, bool) {
	n, ok := e.s().Node(id)
	if !ok {
		return hierarchy.Node{}, false
	}
	out := hierarchy.Node{ID: n.ID, Aria: n.Kind == KindConversation, Form: n.Kind == KindForm, Stump: n.Stump, BranchedLT: n.BranchedLT}
	if meta, _ := e.b.Meta(id); meta != nil {
		out.Owner = meta.MintedBy
	}
	return out, true
}

func (e *hierarchyEngine) Drawn(id string) (string, bool) {
	if e.s().tree == nil {
		return e.Stored(id)
	}
	return e.s().tree.Parent(id)
}

func (e *hierarchyEngine) Stored(id string) (string, bool) {
	return e.s().TopologyAdjacency().From(id)
}

func (e *hierarchyEngine) DrawnChildren(id string) []string {
	if e.s().tree == nil {
		return e.s().TopologyAdjacency().ChildrenOf(id)
	}
	return e.s().tree.Children(id)
}

func (e *hierarchyEngine) Overrides() map[string]string {
	out := map[string]string{}
	if e.s().tree != nil {
		maps.Copy(out, e.s().tree.Edges())
	}
	return out
}

func (e *hierarchyEngine) DeleteSet(id string) []string {
	if e.s().tree == nil {
		return []string{id}
	}
	return e.s().tree.DeleteSet(id)
}

func (e *hierarchyEngine) StorageOrphans(id string) []string {
	if e.s().tree == nil {
		return nil
	}
	return e.s().deleteOrphans(id)
}

func (e *hierarchyEngine) Placement(id string) (string, int64) {
	zone := "local"
	if snap, err := e.b.FormState(id); err == nil {
		if v := snap.Lookup("system.sandbox"); v != nil && *v != "" {
			zone = *v
		}
	}
	return zone, e.b.deadlineOf(id)
}

func (e *hierarchyEngine) Component(id string) ([]string, error) {
	c, err := e.b.Component(id)
	if err != nil {
		return nil, err
	}
	return c.TrunkIDs(), nil
}

func (e *hierarchyEngine) WriteDrawn(set map[string]string, remove []string) error {
	if e.b.closed.Load() {
		return ErrClosed
	}
	w, ok := e.s().tree.(edgeWriter)
	if !ok {
		return hierarchy.ErrUnsupported
	}
	return w.Write(set, remove)
}

func (e *hierarchyEngine) MoveStorage(id, under string) error {
	if e.b.closed.Load() {
		return ErrClosed
	}
	return e.s().move(id, under)
}

type preparedRemove struct {
	marked []string
}

func (e *hierarchyEngine) PrepareRemove(id string) (release func()) {
	if e.b.closed.Load() {
		return func() {}
	}
	marked := e.b.markRemoving(id)
	p := &preparedRemove{marked: marked}
	if _, taken := e.b.preparedRemoves.LoadOrStore(id, p); taken {
		e.b.unmarkRemoving(marked)
		return func() {}
	}
	return func() {
		e.b.preparedRemoves.CompareAndDelete(id, p)
		e.b.unmarkRemoving(marked)
	}
}

func (e *hierarchyEngine) prepared(id string) ([]string, bool) {
	v, ok := e.b.preparedRemoves.Load(id)
	if !ok {
		return nil, false
	}
	p := v.(*preparedRemove)
	taken := orSelf(e.b.store.tree.DeleteSet(id), id)
	for _, t := range taken {
		if !slices.Contains(p.marked, t) {
			return nil, false
		}
	}
	return taken, true
}

func (e *hierarchyEngine) Remove(id string, recursive bool, expect []string, pins map[string]string, formAt uint64) error {
	if e.b.closed.Load() {
		return ErrClosed
	}
	marked := e.b.markRemoving(id)
	defer func() { e.b.unmarkRemoving(marked) }()
	bar := &birthBar{store: e.s()}
	defer bar.lift()
	if taken, ok := e.prepared(id); ok && expect == nil {
		expect = taken
	}
	e.b.atRemoveStage(id, "marked")
	decided, err := bar.decide(id, recursive, expect, pins)
	if err != nil {
		return err
	}
	set := decided.taken
	late := without(set, marked)
	e.b.shiftGoing(late, 1)
	marked = append(marked, late...)
	if formAt != 0 && len(set) > 1 {
		return fmt.Errorf("delete %s at version %d: a conditional delete takes one form, and this one has %d below it", id, formAt, len(set)-1)
	}
	if formAt != 0 {
		if err := e.b.standsAt(id, formAt); err != nil {
			return err
		}
	}
	if err := e.s().carryFor(decided); err != nil {
		return err
	}
	keep, err := e.b.sealForDelete(set, formAt)
	if err != nil {
		return err
	}
	e.b.atRemoveStage(id, "decided")
	if len(keep) == 0 {
		return e.s().carryOutRemoval(decided, e.b.bury, e.b.unlinked)
	}
	return e.b.huskSealed(decided, keep)
}

func (b *XwalBackend) leavesFirst(set []string) []string {
	below := make(map[string]int, len(set))
	for _, t := range set {
		below[t] = len(b.store.tree.DeleteSet(t))
	}
	order := slices.Clone(set)
	slices.SortStableFunc(order, func(a, c string) int { return below[a] - below[c] })
	return order
}

func (b *XwalBackend) sealForDelete(set []string, formAt uint64) (map[string]bool, error) {
	keep := map[string]bool{}
	for _, t := range b.leavesFirst(set) {
		if !huskKind(b.store.trunks.Kind(t)) {
			if formAt != 0 {
				return nil, fmt.Errorf("delete %s at version %d: it is neither a form nor a figaro, so it has no version to judge", t, formAt)
			}
			continue
		}
		force := false
		for _, k := range b.store.tree.DeleteSet(t) {
			force = force || (k != t && keep[k])
		}
		husk, err := b.sealDeleted(t, force, formAt)
		if err != nil {
			return nil, fmt.Errorf("delete %s: %w", t, err)
		}
		if husk {
			keep[t] = true
		}
	}
	return keep, nil
}

func (b *XwalBackend) standsAt(id string, version uint64) error {
	switch v, err := b.FormVersion(id); {
	case err != nil:
		return fmt.Errorf("delete %s at version %d: %w", id, version, err)
	case v != version:
		return fmt.Errorf("delete %s: %w: at version %d, not %d: re-read and retry", id, ErrFormMoved, v, version)
	}
	return nil
}

var errUnreadableForm = errors.New("the form cannot be opened")

func (b *XwalBackend) sealing(id string, seal func(*Form) (bool, error)) (bool, error) {
	for {
		f, err := b.form(id)
		if isTheWholeStores(err) {
			return false, err
		}
		if err != nil {
			return false, fmt.Errorf("%w: %w", errUnreadableForm, err)
		}
		if hook := b.formSealing; hook != nil {
			hook(id)
		}
		decided, err := seal(f)
		if !errors.Is(err, ErrFormClosed) {
			return decided, err
		}
	}
}

func (b *XwalBackend) sealDeleted(id string, force bool, formAt uint64) (bool, error) {
	husk, err := b.sealing(id, func(f *Form) (bool, error) {
		return f.seal("deleted", formAt, func(_, present form.Snapshot) (bool, error) { return force || b.mayBeStudied(id)(present), nil })
	})
	if formAt == 0 && errors.Is(err, errUnreadableForm) {
		present, perr := b.presentOf(id)
		return force || perr != nil || b.mayBeStudied(id)(present), nil
	}
	return husk, err
}

func (b *XwalBackend) huskSealed(decided removal, keep map[string]bool) error {
	order := b.leavesFirst(decided.taken)
	for _, t := range order {
		if keep[t] {
			continue
		}
		if err := b.store.carryOutRemoval(b.store.memberOf(decided, t), b.bury, b.unlinked); err != nil {
			return fmt.Errorf("delete %s beside a studied husk: %w", t, err)
		}
	}
	for _, t := range order {
		if keep[t] {
			b.buryAsHusk(t)
		}
	}
	return nil
}

func (b *XwalBackend) deadlineOf(id string) int64 {
	b.ttlMu.Lock()
	defer b.ttlMu.Unlock()
	b.seedLifetimesLocked()
	if e, ok := b.ttl[id]; ok && e.TTL > 0 {
		return e.DeadlineMS
	}
	return 0
}

func (s *XwalStore) move(id, under string) error {
	node, ok := s.trunks.HeadNode(id)
	if !ok {
		return fmt.Errorf("move: no aria or form %q", id)
	}
	parent := ""
	if under != "" {
		if parent, ok = s.trunks.HeadNode(under); !ok {
			return fmt.Errorf("move: no aria or form %q", under)
		}
	}
	if err := s.trunks.Reparent(node, parent); err != nil {
		if errors.Is(err, ErrMoveCopies) || errors.Is(err, ErrMoveCycle) {
			return fmt.Errorf("move %s under %s: %w: %w", id, under, hierarchy.ErrStorageRefused, err)
		}
		return fmt.Errorf("move %s under %s: %w", id, under, err)
	}
	_, err := s.CleanTopology(false)
	return err
}

func (b *XwalBackend) SetDetachCarry(carry func(ids []string) error) {
	b.store.detachCarry.Store(&carry)
}

func (s *XwalStore) carryOut(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	carry := s.detachCarry.Load()
	if carry == nil {
		return fmt.Errorf("%w: it would detach %v, and nothing is wired to carry their narrowing", ErrNoDetachCarry, ids)
	}
	return (*carry)(ids)
}

type birthBar struct {
	store *XwalStore
	taken []string
	lifts []func()
}

func (b *birthBar) over(ids []string) {
	b.lifts = append(b.lifts, b.store.trunks.BarBirths(ids))
	b.taken = append(b.taken, ids...)
}

func (b *birthBar) lift() {
	for _, lift := range b.lifts {
		lift()
	}
}

func (b *birthBar) decide(id string, recursive bool, expect []string, pins map[string]string) (removal, error) {
	b.over([]string{id})
	for {
		r, err := b.store.decideRemoval(id, recursive, expect, pins)
		if err != nil {
			return removal{}, err
		}
		late := without(r.taken, b.taken)
		if len(late) == 0 {
			return r, nil
		}
		b.over(late)
	}
}

func without(ids, drop []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(drop, id) })
}

type removal struct {
	id      string
	taken   []string
	orphans []string
	homes   map[string]string
}

func (s *XwalStore) decideRemoval(id string, recursive bool, expect []string, pins map[string]string) (removal, error) {
	taken := orSelf(s.tree.DeleteSet(id), id)
	if !recursive && len(taken) > 1 {
		return removal{}, hierarchy.HasChildren(id, len(taken)-1)
	}
	if expect != nil && !sameIDs(taken, expect) {
		return removal{}, fmt.Errorf("%w: %q takes %v, decided on %v", ErrDeleteSetChanged, id, taken, expect)
	}
	s.mu.Lock()
	for _, t := range taken {
		if _, ok := s.trunks.Kind(t); !ok {
			s.mu.Unlock()
			return removal{}, fmt.Errorf("%w: %q would take %s, which the store does not hold", ErrDeleteSetChanged, id, t)
		}
	}
	s.mu.Unlock()
	r := removal{id: id, taken: taken, orphans: s.boundaryOf(taken), homes: map[string]string{}}
	doomed := make(map[string]bool, len(taken))
	for _, t := range taken {
		doomed[t] = true
	}
	stranded := slices.Clone(r.orphans)
	for child, up := range s.tree.Edges() {
		if !doomed[child] && doomed[up] {
			stranded = append(stranded, child)
		}
	}
	for _, child := range stranded {
		home, ok := pins[child]
		if !ok {
			return removal{}, fmt.Errorf("%w: %q strands %s, which the plan does not re-home", ErrDeleteSetChanged, id, child)
		}
		r.homes[child] = home
	}
	return r, nil
}

func (s *XwalStore) memberOf(r removal, member string) removal {
	m := removal{id: member, taken: []string{member}, homes: map[string]string{}}
	for _, id := range s.boundaryOf(m.taken) {
		home, survives := r.homes[id]
		if survives {
			m.homes[id] = home
		}
		if survives || slices.Contains(r.taken, id) {
			m.orphans = append(m.orphans, id)
		}
	}
	for child, up := range s.tree.Edges() {
		if home, ok := r.homes[child]; ok && up == member {
			m.homes[child] = home
		}
	}
	return m
}

func (s *XwalStore) removeLeaf(id string, recursive bool, expect []string, pins map[string]string, bury, unlinked func([]string)) error {
	bar := &birthBar{store: s}
	defer bar.lift()
	r, err := bar.decide(id, recursive, expect, pins)
	if err != nil {
		return err
	}
	if err := s.carryFor(r); err != nil {
		return err
	}
	return s.carryOutRemoval(r, bury, unlinked)
}

func (s *XwalStore) carryFor(r removal) error {
	if err := s.carryOut(r.orphans); err != nil {
		return fmt.Errorf("delete %s: %w", r.id, err)
	}
	return nil
}

func (s *XwalStore) carryOutRemoval(r removal, bury, unlinked func([]string)) error {
	s.deleting.Lock()
	defer s.deleting.Unlock()
	id, taken, homes := r.id, r.taken, r.homes
	stumps := map[string]bool{}
	if bury != nil {
		bury(taken)
	}
	// Repair the boundary first: every survivor reading its history through
	// the delete set absorbs that prefix. Only then unlink, so a crash between
	// the two leaves survivors reading through directories still present.
	for _, orphan := range r.orphans {
		// Boundary speaks in aria ids; Detach addresses the node directory.
		node, ok := s.trunks.HeadNode(orphan)
		if !ok {
			return fmt.Errorf("%w: no node for %s", ErrWouldOrphan, orphan)
		}
		if err := s.trunks.Detach(node); err != nil {
			return fmt.Errorf("%w: detaching %s: %v", ErrWouldOrphan, orphan, err)
		}
	}
	// The hosting stumps are read before the removal.
	snap := s.topologySnapshot()
	stump := snap.byID[id].Stump
	for _, t := range taken {
		if st := snap.byID[t].Stump; st != "" && st != stump {
			stumps[st] = true
		}
	}
	if _, here := s.trunks.Kind(id); here {
		if err := s.removeDecided(id, taken); err != nil {
			return err
		}
	}
	if err := s.removeEach(taken); err != nil {
		return err
	}
	if unlinked != nil {
		unlinked(taken)
	}
	// Presentation is repaired with s.mu released: an edge resolves through
	// the topology snapshot, which takes that lock itself.
	if err := s.tree.Forget(taken...); err != nil {
		slog.Warn("forget presentation edges", "aria", id, "err", err)
	}
	keep := false
	set := map[string]string{}
	var unpin []string
	for orphan, home := range homes {
		if home == "" {
			continue
		}
		if home == stump {
			keep = true
		}
		if up, _ := s.TopologyAdjacency().From(orphan); up == home {
			unpin = append(unpin, orphan)
			continue
		}
		set[orphan] = home
	}
	if w, ok := s.tree.(edgeWriter); ok && (len(set) > 0 || len(unpin) > 0) {
		if err := w.Write(set, unpin); err != nil {
			slog.Warn("rehome detached aria", "pins", set, "err", err)
		}
	}
	// The stump goes only if nothing is left drawn beneath it.
	if !keep {
		s.collectStumpAfterDelete(stump)
	}
	for st := range stumps {
		s.collectStumpAfterDelete(st)
	}
	return nil
}

func (s *XwalStore) removeEach(taken []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range taken {
		if _, ok := s.trunks.Kind(t); !ok {
			continue
		}
		if err := s.trunks.RemoveExactly(t, taken); err != nil {
			return fmt.Errorf("remove %s: %w", t, err)
		}
		s.syncs.forget(t)
	}
	var left []string
	for _, t := range taken {
		if _, ok := s.trunks.Kind(t); ok {
			left = append(left, t)
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("%w: %v outlived their delete", ErrWouldOrphan, left)
	}
	return nil
}
