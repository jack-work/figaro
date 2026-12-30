package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"slices"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/hierarchy"
)

type edgeWriter interface {
	Write(set map[string]string, remove []string) error
	WriteOn(set map[string]string, remove []string, on *uint64, ask func() error) error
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
	if e.s().tree == nil {
		return nil
	}
	return e.s().tree.Edges()
}

func (e *hierarchyEngine) DeleteSet(id string) []string {
	if e.s().tree == nil {
		return []string{id}
	}
	return e.s().tree.DeleteSet(id)
}

func (e *hierarchyEngine) Buried(id string) bool { return e.b.Buried(id) }

func (e *hierarchyEngine) Doomed(id string) bool { return e.b.takesNobody(id) }

func (b *XwalBackend) takesNobody(id string) bool {
	return huskKind(b.store.trunks.Kind(id)) && b.doomed(id)
}

func (e *hierarchyEngine) StorageOrphans(id string) ([]string, error) {
	if err := e.s().everyMarkerReadFor(id); err != nil || e.s().tree == nil {
		return nil, err
	}
	return e.s().deleteOrphans(id), nil
}

func (s *XwalStore) everyMarkerReadFor(id string) error {
	if err := s.trunks.EveryMarkerRead(); !errors.Is(err, ErrUnreadMarker) {
		return err
	}
	taken := []string{id}
	if s.tree != nil {
		taken = orSelf(s.tree.DeleteSet(id), id)
	}
	return s.everyMarkerReadOf(taken)
}

func (s *XwalStore) everyMarkerReadOf(taken []string) error {
	if err := s.trunks.EveryMarkerRead(); !errors.Is(err, ErrUnreadMarker) {
		return err
	}
	touched := make([]string, 0, len(taken))
	for _, id := range taken {
		if node, ok := s.trunks.HeadNode(id); ok {
			touched = append(touched, node)
		}
	}
	return s.trunks.EveryMarkerRead(touched...)
}

func (e *hierarchyEngine) Placement(id string) (string, int64) {
	zone := "local"
	if snap, err := e.b.FormState(id); err != nil {
		zone = hierarchy.UnreadZone(id)
	} else if v := snap.Lookup("system.sandbox"); v != nil && *v != "" {
		zone = *v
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

func (e *hierarchyEngine) Survivors(ids []string) ([]string, error) {
	if err := e.s().everyMarkerReadOf(ids); err != nil || e.s().tree == nil {
		return nil, err
	}
	return e.s().survivorsOfAnySet(ids), nil
}

func (e *hierarchyEngine) WriteDrawn(set map[string]string, remove []string, on *hierarchy.Version, ask func() error) error {
	if e.b.closed.Load() {
		return ErrClosed
	}
	w, ok := e.s().tree.(edgeWriter)
	switch {
	case !ok && len(set)+len(remove) > 0:
		return hierarchy.ErrUnsupported
	case !ok && ask != nil:
		return ask()
	case !ok:
		return nil
	}
	if err := e.b.refuseChildrenOfTheDoomed(maps.Values(set)); err != nil {
		return err
	}
	if err := e.b.refuseChildrenOfTheDoomed(e.fallsBackTo(remove)); err != nil {
		return err
	}
	var at *uint64
	if on != nil {
		at = &on.Drawn
	}
	err := w.WriteOn(set, remove, at, ask)
	if errors.Is(err, ErrFormMoved) {
		return fmt.Errorf("%w: %w", hierarchy.ErrOvertaken, err)
	}
	return err
}

func (e *hierarchyEngine) fallsBackTo(remove []string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, id := range remove {
			up, ok := e.Stored(id)
			if at, _ := e.Drawn(id); !ok || up == "" || up == at || e.b.departing(id) || e.b.doomed(id) {
				continue
			}
			if !yield(up) {
				return
			}
		}
	}
}

func (e *hierarchyEngine) MoveStorage(id, under string) error {
	if e.b.closed.Load() {
		return ErrClosed
	}
	if err := e.b.refuseChildrenOfTheDoomed(slices.Values([]string{under})); err != nil {
		return err
	}
	return e.s().move(id, under)
}

func (e *hierarchyEngine) Remove(id string, recursive bool, expect []string, pins map[string]string, formAt uint64) error {
	if e.b.closed.Load() {
		return ErrClosed
	}
	marked := e.b.markRemoving(id)
	defer func() { e.b.unmarkRemoving(marked) }()
	bar := e.b.birthBar()
	defer bar.lift()
	e.b.atRemoveStage(id, "marked")
	decided, err := bar.decide(id, recursive, expect, homesPlanned(pins))
	if err != nil {
		return err
	}
	set := decided.taken
	late := without(set, marked)
	e.b.shiftGoing(late, 1)
	marked = append(marked, late...)
	for _, t := range set {
		if t != id && e.b.departing(t) {
			return fmt.Errorf("%s below it %w", t, ErrIsMoving)
		}
	}
	dead := slices.DeleteFunc(slices.Clone(set), func(t string) bool { return t == id || !e.b.Buried(t) })
	living := without(set, dead)
	if formAt != 0 && len(living) > 1 {
		return fmt.Errorf("delete %s at version %d: a conditional delete takes one form, and this one has %d below it", id, formAt, len(living)-1)
	}
	if formAt != 0 {
		if err := e.b.standsAt(id, formAt); err != nil {
			return err
		}
	}
	if err := e.s().carryFor(decided); err != nil {
		return err
	}
	e.b.atRemoveStage(id, "carried")
	keep, sealed, err := e.b.sealForDelete(set, formAt)
	if err == nil {
		e.b.atRemoveStage(id, "decided")
		err = e.b.carryOutSealed(decided, keep)
	}
	gone := without(sealed, dead)
	if err == nil || len(gone) == 0 {
		return err
	}
	e.b.burySealed(gone, nil)
	return &hierarchy.PartlyGoneError{Gone: gone, Spared: without(living, gone), Err: err}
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

func (b *XwalBackend) sealForDelete(set []string, formAt uint64) (keep map[string]bool, sealed []string, err error) {
	keep = map[string]bool{}
	for _, t := range b.leavesFirst(set) {
		if !huskKind(b.store.trunks.Kind(t)) {
			if formAt != 0 {
				return nil, sealed, fmt.Errorf("delete %s at version %d: it is neither a form nor a figaro, so it has no version to judge", t, formAt)
			}
			continue
		}
		force := false
		for _, k := range b.store.tree.DeleteSet(t) {
			force = force || (k != t && keep[k])
		}
		at := formAt
		if b.Buried(t) {
			at = 0
		}
		husk, err := b.sealDeleted(t, force, at)
		if err != nil {
			return nil, sealed, fmt.Errorf("delete %s: %w", t, err)
		}
		sealed = append(sealed, t)
		if husk {
			keep[t] = true
		}
	}
	return keep, sealed, nil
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
		if IsTheWholeStores(err) {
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

func (b *XwalBackend) carryOutSealed(r removal, keep map[string]bool) error {
	b.store.deleting.Lock()
	defer b.store.deleting.Unlock()
	if err := b.store.cutFree(r); err != nil {
		return fmt.Errorf("delete %s: %w", r.id, err)
	}
	if len(keep) == 0 {
		return b.store.unlink(r, b.bury, b.unlinked)
	}
	order := b.leavesFirst(r.taken)
	for _, t := range order {
		if keep[t] {
			continue
		}
		if err := b.store.unlink(b.store.memberOf(r, t), b.bury, b.unlinked); err != nil {
			return fmt.Errorf("delete %s beside a studied husk: %w", t, err)
		}
	}
	for _, t := range order {
		if keep[t] && !b.IsHusk(t) {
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
		return e.PlacedUntil()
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
	return nil
}

func (b *XwalBackend) SetDetachCarry(carry func(ids []string) error) {
	ofTheLiving := func(ids []string) error {
		living := slices.DeleteFunc(slices.Clone(ids), b.doomed)
		if len(living) == 0 {
			return nil
		}
		return carry(living)
	}
	b.store.detachCarry.Store(&ofTheLiving)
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
	dead  func(id string) bool
	taken []string
	lifts []func()
}

func (b *XwalBackend) birthBar() *birthBar { return &birthBar{store: b.store, dead: b.Buried} }

func (b *birthBar) over(ids []string) {
	b.lifts = append(b.lifts, b.store.trunks.BarBirths(ids))
	b.taken = append(b.taken, ids...)
}

func (b *birthBar) lift() {
	for _, lift := range b.lifts {
		lift()
	}
}

func (b *birthBar) decide(id string, recursive bool, expect []string, home homing) (removal, error) {
	b.over([]string{id})
	for {
		r, err := b.store.decideRemoval(id, recursive, expect, home, b.dead)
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
	held    []string
	beside  []string
	homes   map[string]string
}

type homing func(child string, doomed map[string]bool) (home string, planned bool)

func homesPlanned(pins map[string]string) homing {
	return func(child string, _ map[string]bool) (string, bool) {
		home, ok := pins[child]
		return home, ok
	}
}

func (s *XwalStore) homeAsDrawn(child string, doomed map[string]bool) (string, bool) {
	up, _ := s.tree.Parent(child)
	for range doomed {
		if !doomed[up] {
			break
		}
		up, _ = s.tree.Parent(up)
	}
	return up, true
}

func (s *XwalStore) decideRemoval(id string, recursive bool, expect []string, home homing, dead func(string) bool) (removal, error) {
	if err := s.everyMarkerReadFor(id); err != nil {
		return removal{}, err
	}
	taken := orSelf(s.tree.DeleteSet(id), id)
	beside := func(ids []string) []string {
		return slices.DeleteFunc(slices.Clone(ids), func(t string) bool { return t == id || dead(t) })
	}
	if below := beside(taken); !recursive && len(below) > 0 {
		return removal{}, hierarchy.HasChildren(id, len(below))
	}
	if expect != nil && !sameIDs(beside(taken), beside(expect)) {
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
	r := removal{id: id, taken: taken, orphans: s.survivorsOfAClosedSet(taken), homes: map[string]string{}}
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
		to, ok := home(child, doomed)
		if !ok && dead(child) {
			to, ok = s.homeAsDrawn(child, doomed)
		}
		if !ok {
			return removal{}, fmt.Errorf("%w: %q strands %s, which the plan does not re-home", ErrDeleteSetChanged, id, child)
		}
		r.homes[child] = to
	}
	return r, nil
}

func (s *XwalStore) memberOf(r removal, member string) removal {
	taken := []string{member}
	return removal{id: member, taken: taken, beside: s.survivorsOfAClosedSet(taken), homes: r.homes}
}

func (s *XwalStore) removeLeaf(id string, bury, unlinked func([]string)) error {
	bar := &birthBar{store: s, dead: func(string) bool { return false }}
	defer bar.lift()
	r, err := bar.decide(id, false, nil, s.homeAsDrawn)
	if err != nil {
		return err
	}
	return s.carryOutRemoval(r, bury, unlinked)
}

func (s *XwalStore) carryFor(r removal) error {
	if err := s.carryOut(s.stillHere(r.orphans)); err != nil {
		return fmt.Errorf("delete %s: %w", r.id, err)
	}
	return nil
}

func (s *XwalStore) stillHere(ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		_, here := s.trunks.Kind(id)
		return !here
	})
}

func (s *XwalStore) carryOutRemoval(r removal, bury, unlinked func([]string)) error {
	s.deleting.Lock()
	defer s.deleting.Unlock()
	if err := s.cutFree(r); err != nil {
		return fmt.Errorf("delete %s: %w", r.id, err)
	}
	return s.unlink(r, bury, unlinked)
}

func (s *XwalStore) cutFree(r removal) error {
	if err := s.pin(r.homes); err != nil {
		return err
	}
	free := map[string]string{}
	for _, orphan := range s.stillHere(r.orphans) {
		if err := s.cutOneFree(orphan); err != nil {
			s.rehome(free)
			return err
		}
		free[orphan] = r.homes[orphan]
	}
	s.rehome(r.homes)
	return nil
}

func (s *XwalStore) pin(homes map[string]string) error {
	w, draws := s.tree.(edgeWriter)
	set := maps.Clone(homes)
	maps.DeleteFunc(set, func(child, home string) bool { return home == "" || len(s.stillHere([]string{child})) == 0 })
	if !draws || len(set) == 0 {
		return nil
	}
	if err := w.Write(set, nil); err != nil {
		return fmt.Errorf("the places of who stays: %w", err)
	}
	return nil
}

func (s *XwalStore) cutOneFree(orphan string) error {
	if err := s.carryOut([]string{orphan}); err != nil {
		return err
	}
	if err := s.awaitParentSyncs(orphan); err != nil {
		return fmt.Errorf("the scopes %s takes along: %w", orphan, err)
	}
	return s.detach(orphan)
}

type fate int

const (
	cutFree fate = iota
	passedOver
	heldUntilRead
)

func everybodyIsCutFree(string) fate { return cutFree }

func (s *XwalStore) stayingWhereDrawn(taken []string, fateOf func(survivor string) fate) removal {
	r := removal{taken: taken, homes: map[string]string{}}
	doomed := make(map[string]bool, len(taken))
	for _, id := range taken {
		doomed[id] = true
	}
	for _, survivor := range s.survivorsOfAnySet(taken) {
		switch fateOf(survivor) {
		case cutFree:
			r.orphans = append(r.orphans, survivor)
			r.homes[survivor], _ = s.homeAsDrawn(survivor, doomed)
		case heldUntilRead:
			r.held = append(r.held, survivor)
		}
	}
	return r
}

func (s *XwalStore) placeSurvivors(dead []string, fateOf func(survivor string) fate) removal {
	r := s.stayingWhereDrawn(dead, fateOf)
	set := maps.Clone(r.homes)
	maps.DeleteFunc(set, func(_, home string) bool { return home == "" })
	if w, ok := s.tree.(edgeWriter); ok && len(set) > 0 {
		if err := w.Write(set, nil); err != nil {
			slog.Warn("the places of those a deleted figaro leaves behind", "places", set, "err", err)
		}
	}
	return r
}

func (s *XwalStore) cutFreeWhoCanBe(r removal, takesNobody func(id string) bool) {
	for _, orphan := range r.orphans {
		if !s.inheritsFrom(orphan, r.taken) {
			continue
		}
		home, _ := s.tree.Parent(orphan)
		if err := s.cutOneFree(orphan); err != nil {
			slog.Warn("delete: a figaro whose history runs through a deleted one is not cut free yet, so that one stays", "aria", orphan, "err", err)
			continue
		}
		if !takesNobody(home) {
			s.keepPlace(orphan, home)
		}
	}
}

func (s *XwalStore) keepPlace(id, home string) {
	if _, drawn := s.tree.Edges()[id]; drawn || home == "" || len(s.stillHere([]string{id, home})) < 2 {
		return
	}
	s.rehome(map[string]string{id: home})
}

func (s *XwalStore) inheritsFrom(id string, dead []string) bool {
	at := s.TopologyAdjacency()
	for up, ok := at.From(id); ok && up != ""; up, ok = at.From(up) {
		if slices.Contains(dead, up) {
			return true
		}
	}
	return false
}

func (s *XwalStore) stillInherited(r removal) map[string]bool {
	bound := map[string]bool{}
	at := s.TopologyAdjacency()
	for _, survivor := range slices.Concat(r.orphans, r.held) {
		if !s.inheritsFrom(survivor, r.taken) {
			continue
		}
		for up, ok := at.From(survivor); ok && up != ""; up, ok = at.From(up) {
			bound[up] = true
		}
	}
	return bound
}

func (s *XwalStore) storedTrees(ids []string) [][]string {
	in := make(map[string]bool, len(ids))
	for _, id := range ids {
		in[id] = true
	}
	at := s.TopologyAdjacency()
	rootOf := func(id string) string {
		for up, ok := at.From(id); ok && in[up]; up, ok = at.From(up) {
			id = up
		}
		return id
	}
	var roots []string
	trees := map[string][]string{}
	for _, id := range ids {
		root := rootOf(id)
		if trees[root] == nil {
			roots = append(roots, root)
			trees[root] = []string{root}
		}
		if id != root {
			trees[root] = append(trees[root], id)
		}
	}
	out := make([][]string, 0, len(roots))
	for _, root := range roots {
		out = append(out, trees[root])
	}
	return out
}

func (s *XwalStore) detach(id string) error {
	node, ok := s.trunks.HeadNode(id)
	if !ok {
		return fmt.Errorf("%w: no node for %s", ErrWouldOrphan, id)
	}
	if err := s.trunks.Detach(node); err != nil {
		return fmt.Errorf("%w: detaching %s: %v", ErrWouldOrphan, id, err)
	}
	return nil
}

func (s *XwalStore) rehome(homes map[string]string) {
	set := map[string]string{}
	var unpin []string
	for child, home := range homes {
		if _, here := s.trunks.Kind(child); home == "" || !here {
			continue
		}
		if up, _ := s.TopologyAdjacency().From(child); up == home {
			unpin = append(unpin, child)
			continue
		}
		set[child] = home
	}
	if w, ok := s.tree.(edgeWriter); ok && (len(set) > 0 || len(unpin) > 0) {
		if err := w.Write(set, unpin); err != nil {
			slog.Warn("rehome detached aria", "pins", set, "err", err)
		}
	}
}

func (s *XwalStore) unlink(r removal, bury, unlinked func([]string)) error {
	id, taken := r.id, s.stillHere(r.taken)
	if len(taken) == 0 {
		return nil
	}
	if bury != nil {
		bury(taken)
	}
	for _, member := range s.stillHere(r.beside) {
		if err := s.detach(member); err != nil {
			return err
		}
	}
	snap := s.topologySnapshot()
	stump := snap.byID[id].Stump
	stumps := map[string]bool{}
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
	if err := s.tree.Forget(taken...); err != nil {
		slog.Warn("forget presentation edges", "aria", id, "err", err)
	}
	keep := false
	for child, home := range r.homes {
		_, here := s.trunks.Kind(child)
		keep = keep || here && home == stump
	}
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
