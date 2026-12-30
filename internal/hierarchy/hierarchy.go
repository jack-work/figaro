package hierarchy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync/atomic"
	"time"
)

type Tree int

const (
	Drawn Tree = iota + 1
	Storage
)

func (t Tree) String() string {
	switch t {
	case Drawn:
		return "drawn"
	case Storage:
		return "storage"
	}
	return "tree?"
}

type Op int

const (
	Promote Op = iota + 1
	Demote
	Arrange
	Place
	Restore
	Kill
	Sweep
	Purge
	Discard
	Reap
	Depart
	Seat
)

func (o Op) String() string {
	switch o {
	case Promote:
		return "promote"
	case Demote:
		return "demote"
	case Arrange:
		return "arrange"
	case Place:
		return "place"
	case Restore:
		return "restore"
	case Kill:
		return "kill"
	case Sweep:
		return "sweep"
	case Purge:
		return "purge"
	case Discard:
		return "discard"
	case Reap:
		return "reap"
	case Depart:
		return "depart"
	case Seat:
		return "seat"
	}
	return "op?"
}

func (o Op) Deletes() bool {
	return o == Kill || o == Sweep || o == Purge || o == Discard || o == Reap || o == Depart
}

func (o Op) committedByCaller() bool { return o == Reap || o == Restore || o == Depart }

type Principal struct {
	Name    string
	System  bool
	Subject any
}

var System = Principal{System: true}

type Move struct {
	Node, From, To string
	Tree           Tree
	NodeOwner      string
	ToOwner        string
	Rehome         bool
	WithinLineage  bool
	FromBelow      bool
	ToReceiver     bool
	ToFigaro       bool
	Home           bool
	Lift           bool
}

type Version struct {
	Epoch  string
	Stored uint64
	Drawn  uint64
}

func (v Version) IsZero() bool { return v == Version{} }

type Plan struct {
	Op        Op
	Node      string
	Levels    int
	To        string
	Parents   map[string]string
	Restore   []string
	Revive    []string
	Storage   bool
	Recursive bool
	Lift      bool
	IfVersion Version
	FormAt    uint64
	Consent   *Consent
	Retires   bool

	Moves  []Move
	Delete []string

	Version Version
}

type Verdict struct {
	Park    string
	Accepts []string
	Until   time.Time
}

type Consent struct {
	Parent string
	By     Principal
}

type Guard interface {
	Check(ctx context.Context, by Principal, p Plan) (Verdict, error)
	MayConsent(ctx context.Context, by Principal, parent string) error
	Readmit(ctx context.Context, by Principal) (Principal, error)
}

type Proposal struct {
	ID      string
	Parent  string
	By      Principal
	Plan    Plan
	Accepts []string
	Expires time.Time
}

const (
	ProposalTTL                  = 24 * time.Hour
	ProposalsPerParent           = 16
	ProposalsPerProposerOnParent = 4
	ProposalsPerProposer         = 64
)

type ParkedError struct{ Proposal Proposal }

func (e *ParkedError) Error() string {
	return fmt.Sprintf("%s %s as proposal %s", ErrParked, e.Proposal.Parent, e.Proposal.ID)
}

func (e *ParkedError) Is(target error) bool { return target == ErrParked }

type Node struct {
	ID         string
	Aria       bool
	Form       bool
	Stump      string
	BranchedLT uint64
	Owner      string
}

type Engine interface {
	Version() Version
	Node(id string) (Node, bool)
	Drawn(id string) (string, bool)
	Stored(id string) (string, bool)
	DrawnChildren(id string) []string
	Overrides() map[string]string
	DeleteSet(id string) []string
	StorageOrphans(id string) ([]string, error)
	Component(id string) ([]string, error)
	Placement(id string) (zone string, deadlineMS int64)
	Survivors(ids []string) ([]string, error)
	WriteDrawn(set map[string]string, remove []string, on *Version, ask func() error) error
	MoveStorage(id, under string) error
	Remove(id string, recursive bool, expect []string, pins map[string]string, formAt uint64) error
}

var (
	ErrNoGuard        = errors.New("hierarchy: no guard: every plan is refused")
	ErrStale          = errors.New("hierarchy: the topology moved since the plan was made")
	ErrPlanMismatch   = errors.New("hierarchy: the plan's moves are not what the operation does")
	ErrDrawnOnly      = errors.New("hierarchy: this move may change only the drawn tree")
	ErrStorageRefused = errors.New("hierarchy: the store refused the storage move")
	ErrAtTop          = errors.New("hierarchy: nothing above to promote into")
	ErrHasBranches    = errors.New("aria has live branches")
	ErrUnsupported    = errors.New("hierarchy: this store keeps no presentation hierarchy")
	ErrParked         = errors.New("hierarchy: the plan waits on its receiving parent")
	ErrNotUnder       = errors.New("hierarchy: this op writes edges and commits only through Apply")
	ErrNotApply       = errors.New("hierarchy: this op's commit belongs to its caller: use Under")
	ErrNoProposal     = errors.New("hierarchy: no such proposal waits on that parent")
	ErrQueueFull      = errors.New("hierarchy: too many proposals already wait")
	ErrManyParents    = errors.New("hierarchy: the plan needs consent from more than one receiving parent")
	ErrProposerGone   = errors.New("hierarchy: the proposer is no longer admitted")
	ErrOvertaken      = errors.New("hierarchy: the tree went on changing while this change was judged; try again")
	ErrLiftRecursive  = errors.New("hierarchy: a kill that lifts its children takes nothing under it")
)

func HasChildren(id string, n int) error {
	return fmt.Errorf("%w: %q has %d under it; kill -r takes them too, kill --keep-children lifts them to its parent", ErrHasBranches, id, n)
}

type Hierarchy struct {
	eng    Engine
	guard  Guard
	now    func() time.Time
	claims claims
	parked atomic.Pointer[map[string]Proposal]
}

func New(e Engine, g Guard) *Hierarchy {
	return &Hierarchy{eng: e, guard: g, now: time.Now}
}

func (h *Hierarchy) WithClock(now func() time.Time) *Hierarchy {
	h.now = now
	return h
}

func (h *Hierarchy) Version() Version {
	if h == nil || h.eng == nil {
		return Version{}
	}
	return h.eng.Version()
}

func (h *Hierarchy) Drawn(id string) (string, bool) {
	if h == nil || h.eng == nil {
		return "", false
	}
	return h.eng.Drawn(id)
}

func (h *Hierarchy) DrawnByHand(id string) (string, bool) {
	if h == nil || h.eng == nil {
		return "", false
	}
	over := h.eng.Overrides()[id]
	if stored, _ := h.eng.Stored(id); over == "" || over == stored {
		return "", false
	}
	return over, true
}

func (h *Hierarchy) buried(id string) bool {
	e, ok := h.eng.(interface{ Buried(id string) bool })
	return ok && e.Buried(id)
}

func (h *Hierarchy) doomed(id string) bool {
	e, ok := h.eng.(interface{ Doomed(id string) bool })
	return ok && e.Doomed(id)
}

func (h *Hierarchy) takesNobody(id string) bool { return h.buried(id) || h.doomed(id) }

func (h *Hierarchy) living(ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), h.buried)
}

func (h *Hierarchy) livingChildren(id string) []string {
	return h.living(h.eng.DrawnChildren(id))
}

func (h *Hierarchy) Children(id string) []string {
	if h == nil || h.eng == nil {
		return nil
	}
	return h.livingChildren(id)
}

func (h *Hierarchy) Check(ctx context.Context, by Principal, p Plan) (Plan, error) {
	p.Consent = nil
	return h.settled(ctx, func() (Plan, error) {
		plan, v, err := h.judge(ctx, by, p)
		if err == nil && v.Park != "" {
			err = fmt.Errorf("%w %s", ErrParked, v.Park)
		}
		return plan, err
	})
}

func (h *Hierarchy) Draws() bool {
	if h == nil || h.eng == nil {
		return false
	}
	d, ok := h.eng.(interface{ Draws() bool })
	return !ok || d.Draws()
}

func (h *Hierarchy) Apply(ctx context.Context, by Principal, p Plan) (Plan, error) {
	if p.Op.committedByCaller() {
		return p, fmt.Errorf("%w: %s", ErrNotApply, p.Op)
	}
	p.Consent = nil
	return h.change(ctx, by, p, func(plan Plan, v Verdict, mine map[string]bool) (Plan, error) {
		if v.Park != "" {
			return plan, h.park(by, plan, v)
		}
		return h.commit(plan, mine)
	})
}

type committer interface {
	Moved(moves []Move)
	AfterCommit(Plan)
}

func (h *Hierarchy) moved(moves []Move) {
	if c, ok := h.guard.(committer); ok {
		c.Moved(moves)
	}
}

func (h *Hierarchy) park(by Principal, plan Plan, v Verdict) error {
	if plan.Op.Deletes() || plan.Op == Restore || plan.Op == Seat {
		return fmt.Errorf("%w %s: %s never waits", ErrParked, v.Park, plan.Op)
	}
	expires := h.now().Add(ProposalTTL)
	if !v.Until.IsZero() && v.Until.Before(expires) {
		if !v.Until.After(h.now()) {
			return fmt.Errorf("%w: its admission lapsed at %s", ErrProposerGone, v.Until.Format(time.RFC3339))
		}
		expires = v.Until
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	prop := Proposal{
		ID:      hex.EncodeToString(b[:]),
		Parent:  v.Park,
		By:      by,
		Plan:    plan,
		Accepts: slices.Clone(v.Accepts),
		Expires: expires,
	}
	if err := h.proposals(func(waiting map[string]Proposal) error {
		if err := roomFor(prop, waiting); err != nil {
			return err
		}
		waiting[prop.ID] = prop
		return nil
	}); err != nil {
		return err
	}
	return &ParkedError{Proposal: prop}
}

func roomFor(prop Proposal, parked map[string]Proposal) error {
	waiting, mine, mineHere := 0, 0, 0
	for _, p := range parked {
		here := p.Parent == prop.Parent
		if here {
			waiting++
		}
		if p.By.Name == prop.By.Name {
			mine++
			if here {
				mineHere++
			}
		}
	}
	switch {
	case waiting >= ProposalsPerParent:
		return fmt.Errorf("%w: %s holds %d", ErrQueueFull, prop.Parent, waiting)
	case mineHere >= ProposalsPerProposerOnParent:
		return fmt.Errorf("%w: %s already has %d waiting on %s", ErrQueueFull, prop.By.Name, mineHere, prop.Parent)
	case mine >= ProposalsPerProposer:
		return fmt.Errorf("%w: %s already has %d waiting", ErrQueueFull, prop.By.Name, mine)
	}
	return nil
}

func (h *Hierarchy) proposals(edit func(waiting map[string]Proposal) error) error {
	for {
		old := h.parked.Load()
		next := map[string]Proposal{}
		if old != nil {
			maps.Copy(next, *old)
		}
		now := h.now()
		maps.DeleteFunc(next, func(_ string, p Proposal) bool { return !now.Before(p.Expires) })
		if err := edit(next); err != nil {
			return err
		}
		if h.parked.CompareAndSwap(old, &next) {
			return nil
		}
	}
}

func (h *Hierarchy) Parked(parent string) []Proposal {
	var out []Proposal
	_ = h.proposals(func(waiting map[string]Proposal) error {
		out = nil
		for _, p := range waiting {
			if p.Parent == parent {
				out = append(out, p)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Expires.Before(out[j].Expires) })
	return out
}

func (h *Hierarchy) takeProposal(ctx context.Context, by Principal, parent, id string) (Proposal, error) {
	if h == nil || h.guard == nil {
		return Proposal{}, ErrNoGuard
	}
	var prop Proposal
	find := func(waiting map[string]Proposal) error {
		p, ok := waiting[id]
		if !ok || p.Parent != parent {
			return ErrNoProposal
		}
		prop = p
		return nil
	}
	if err := h.proposals(find); err != nil {
		return Proposal{}, err
	}
	if err := h.guard.MayConsent(ctx, by, parent); err != nil {
		return Proposal{}, err
	}
	err := h.proposals(func(waiting map[string]Proposal) error {
		if err := find(waiting); err != nil {
			return err
		}
		delete(waiting, id)
		return nil
	})
	return prop, err
}

func (h *Hierarchy) Accept(ctx context.Context, by Principal, parent, id string) (Plan, error) {
	prop, err := h.takeProposal(ctx, by, parent, id)
	if err != nil {
		return Plan{}, err
	}
	proposer, err := h.guard.Readmit(ctx, prop.By)
	if err != nil {
		return Plan{}, fmt.Errorf("%w: %w", ErrProposerGone, err)
	}
	asked := prop.Plan
	asked.Moves, asked.Delete, asked.Version = nil, nil, Version{}
	asked.Consent = &Consent{Parent: parent, By: by}
	plan, err := h.change(ctx, proposer, asked, func(plan Plan, v Verdict, mine map[string]bool) (Plan, error) {
		if v.Park != "" {
			return plan, fmt.Errorf("%w %s: the topology changed since %s was proposed", ErrParked, v.Park, id)
		}
		return h.commit(plan, mine)
	})
	if gaveUp(err) {
		_ = h.proposals(func(waiting map[string]Proposal) error { waiting[id] = prop; return nil })
	}
	return plan, err
}

func gaveUp(err error) bool {
	var busy *BusyError
	return errors.As(err, &busy) || errors.Is(err, ErrOvertaken)
}

func (h *Hierarchy) Refuse(ctx context.Context, by Principal, parent, id string) error {
	_, err := h.takeProposal(ctx, by, parent, id)
	return err
}

func (h *Hierarchy) Under(ctx context.Context, by Principal, p Plan, commit func(Plan) error) (Plan, error) {
	if !p.Op.committedByCaller() {
		return p, fmt.Errorf("%w: %s", ErrNotUnder, p.Op)
	}
	p.Consent = nil
	return h.change(ctx, by, p, func(plan Plan, v Verdict, mine map[string]bool) (Plan, error) {
		if v.Park != "" {
			return plan, fmt.Errorf("%w %s: %s never waits", ErrParked, v.Park, plan.Op)
		}
		if err := h.placing(plan, mine, func() error { return commit(plan) }); err != nil {
			return plan, err
		}
		if plan.Op == Depart {
			return plan, h.forgetDeparted(plan)
		}
		return plan, nil
	})
}

const (
	patience   = 30 * time.Second
	firstPause = 200 * time.Microsecond
	longPause  = 20 * time.Millisecond
)

type endedError struct{ error }

func (h *Hierarchy) settled(ctx context.Context, try func() (Plan, error)) (Plan, error) {
	pause, started := firstPause, time.Now()
	for {
		at := h.Version()
		plan, err := try()
		if err == nil {
			return plan, nil
		}
		var ended *endedError
		if errors.As(err, &ended) {
			return plan, ended.error
		}
		var busy *BusyError
		switch waits := errors.As(err, &busy); {
		case ctx.Err() != nil || time.Since(started) > patience:
			return plan, err
		case waits:
			select {
			case <-ctx.Done():
			case <-time.After(pause):
			}
			pause = min(2*pause, longPause)
		case !errors.Is(err, ErrOvertaken) && at.Drawn == h.Version().Drawn:
			return plan, err
		}
	}
}

func (h *Hierarchy) change(ctx context.Context, by Principal, asked Plan, act func(Plan, Verdict, map[string]bool) (Plan, error)) (Plan, error) {
	return h.settled(ctx, func() (Plan, error) {
		plan, v, err := h.judge(ctx, by, asked)
		if err != nil {
			return plan, err
		}
		mine := map[string]bool{}
		if touchesMoreThanEdges(asked) {
			mine = touched(plan)
			release, err := h.claims.take(mine, asked.Op)
			if err != nil {
				return plan, err
			}
			defer release()
			h.letEarlierWritesLand()
			if plan, v, err = h.judge(ctx, by, asked); err != nil {
				return plan, err
			}
			for id := range touched(plan) {
				if !mine[id] {
					return plan, fmt.Errorf("%w: %s came to %s", ErrOvertaken, id, asked.Node)
				}
			}
		}
		plan, err = act(plan, v, mine)
		if err != nil && !gaveUp(err) {
			err = &endedError{err}
		}
		if err != nil {
			return plan, err
		}
		if c, ok := h.guard.(committer); ok {
			c.AfterCommit(plan)
		}
		return plan, nil
	})
}

func (h *Hierarchy) letEarlierWritesLand() { _ = h.eng.WriteDrawn(nil, nil, nil, nil) }

func touchesMoreThanEdges(p Plan) bool {
	return p.Op.Deletes() || p.Op == Place || p.Op == Seat || p.Op == Demote || p.Op == Arrange && p.Storage
}

func touched(p Plan) map[string]bool {
	ids := map[string]bool{}
	for _, id := range p.Delete {
		ids[id] = true
	}
	for _, m := range p.Moves {
		if p.Op.Deletes() || m.Tree == Storage || m.Node == p.Node {
			ids[m.Node] = true
			if p.Op == Seat || p.Op == Demote {
				ids[m.To] = true
			}
		}
	}
	return ids
}

func (h *Hierarchy) judge(ctx context.Context, by Principal, p Plan) (Plan, Verdict, error) {
	if h == nil || h.guard == nil {
		return p, Verdict{}, ErrNoGuard
	}
	if h.eng == nil {
		return p, Verdict{}, ErrUnsupported
	}
	now := h.eng.Version()
	if !p.IfVersion.IsZero() && p.IfVersion != now {
		return p, Verdict{}, fmt.Errorf("%w: at %+v, not %+v", ErrStale, now, p.IfVersion)
	}
	plan, err := h.derive(p)
	if err != nil {
		return plan, Verdict{}, err
	}
	plan.Version = now
	if handed := len(p.Moves) > 0 || p.Delete != nil; handed && !sameEffect(p, plan) {
		return plan, Verdict{}, fmt.Errorf("%w: %s %s", ErrPlanMismatch, p.Op, p.Node)
	}
	v, err := h.guard.Check(ctx, by, plan)
	if errors.Is(err, ErrDrawnOnly) && hasStorage(plan) {
		plan = drawnOnly(plan)
		v, err = h.guard.Check(ctx, by, plan)
	}
	if err != nil {
		return plan, Verdict{}, err
	}
	return plan, v, nil
}

func hasStorage(p Plan) bool {
	return slices.ContainsFunc(p.Moves, func(m Move) bool { return m.Tree == Storage })
}

func drawnOnly(p Plan) Plan {
	moves := slices.Clone(p.Moves)
	for i := range moves {
		moves[i].Tree = Drawn
	}
	p.Moves = moves
	return p
}

func sameEffect(handed, derived Plan) bool {
	if handed.Delete != nil && !sameSet(handed.Delete, derived.Delete) {
		return false
	}
	if len(handed.Moves) == 0 {
		return true
	}
	key := func(m Move) [3]string { return [3]string{m.Node, m.From, m.To} }
	a := make(map[[3]string]int, len(handed.Moves))
	for _, m := range handed.Moves {
		a[key(m)]++
	}
	for _, m := range derived.Moves {
		if a[key(m)] == 0 {
			return false
		}
		a[key(m)]--
	}
	for _, n := range a {
		if n != 0 {
			return false
		}
	}
	return true
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		if seen[s] == 0 {
			return false
		}
		seen[s]--
	}
	return true
}

type overlay struct {
	eng   Engine
	moved map[string]string
	from  map[string]string
	order []string
}

func newOverlay(e Engine) *overlay {
	return &overlay{eng: e, moved: map[string]string{}, from: map[string]string{}}
}

func (o *overlay) parent(id string) (string, bool) {
	if p, ok := o.moved[id]; ok {
		return p, true
	}
	return o.eng.Drawn(id)
}

func (o *overlay) set(id, to string) {
	if _, ok := o.from[id]; !ok {
		was, _ := o.eng.Drawn(id)
		o.from[id] = was
		o.order = append(o.order, id)
	}
	o.moved[id] = to
}

func (o *overlay) moves(tree map[string]Tree) []Move {
	var out []Move
	for _, id := range o.order {
		to := o.moved[id]
		t := tree[id]
		if t == 0 {
			t = Drawn
		}
		if to == o.from[id] && t == Drawn {
			continue
		}
		out = append(out, Move{Node: id, From: o.from[id], To: to, Tree: t})
	}
	return out
}

func (h *Hierarchy) derive(p Plan) (Plan, error) {
	out := p
	out.Moves, out.Delete, out.Version = nil, nil, Version{}
	var err error
	if p.Lift {
		if p.Op == Purge {
			out.Delete, out.Moves, err = h.derivePurgeOf(p.Node, p.Delete)
		} else {
			out.Delete, out.Moves, err = h.deriveLift(p.Op, p.Node, p.Recursive)
		}
		h.annotate(out.Moves)
		return out, err
	}
	switch p.Op {
	case Promote:
		out.Moves, out.Levels, err = h.derivePromote(p.Node, p.Levels)
	case Demote:
		out.Moves, out.To, err = h.deriveDemote(p.Node, p.To)
	case Arrange:
		out.Moves, err = h.deriveArrange(p.Parents, p.Restore, p.Storage)
	case Place:
		out.Moves, err = h.derivePlace(p.Node, p.To)
	case Seat:
		out.Moves, err = h.deriveSeat(p.Node, p.To)
	case Restore:
		for _, id := range p.Revive {
			if _, ok := h.eng.Node(id); !ok {
				return out, fmt.Errorf("restore: no node %q", id)
			}
		}
	case Kill, Sweep, Purge, Discard:
		out.Delete, out.Moves, err = h.deriveDelete(p.Node, p.Recursive || p.Op != Kill && p.Op != Discard)
		if err == nil && p.Op == Discard && len(out.Delete) != 1 {
			err = fmt.Errorf("%w: %q has %d", ErrHasBranches, p.Node, len(out.Delete)-1)
		}
	case Reap:
		out.Delete, _, err = h.deriveDelete(p.Node, true)
	case Depart:
		out.Delete, out.Moves, err = h.deriveDepart(p.Node)
	default:
		return out, fmt.Errorf("hierarchy: unknown op %d", p.Op)
	}
	if err != nil {
		return out, err
	}
	h.annotate(out.Moves)
	return out, nil
}

func (h *Hierarchy) annotate(moves []Move) {
	for i := range moves {
		m := &moves[i]
		if n, ok := h.eng.Node(m.Node); ok {
			m.NodeOwner = n.Owner
		}
		if n, ok := h.eng.Node(m.To); ok {
			m.ToOwner = n.Owner
			m.ToReceiver, m.ToFigaro = n.Aria || n.Form, n.Aria
		}
		up, _ := h.eng.Stored(m.Node)
		m.Home = m.To != "" && m.To == up
		m.WithinLineage = h.storedBelow(m.To, m.Node)
		m.FromBelow = h.drawnBelow(m.Node, m.To)
	}
}

func (h *Hierarchy) drawnBelow(node, ancestor string) bool {
	return standsBelow(h.eng.Drawn, node, ancestor)
}

func standsBelow(parentOf func(string) (string, bool), node, ancestor string) bool {
	if ancestor == "" {
		return false
	}
	seen := map[string]bool{node: true}
	at, _ := parentOf(node)
	for at != "" && !seen[at] {
		if at == ancestor {
			return true
		}
		seen[at] = true
		at, _ = parentOf(at)
	}
	return false
}

func (h *Hierarchy) storedBelow(to, node string) bool {
	from, ok := h.eng.Stored(node)
	if !ok || from == "" || to == "" {
		return false
	}
	seen := map[string]bool{}
	for at := to; at != "" && !seen[at]; at, _ = h.eng.Stored(at) {
		if at == node {
			return false
		}
		if at == from {
			return true
		}
		seen[at] = true
	}
	return false
}

func (h *Hierarchy) isAria(id string) bool {
	n, ok := h.eng.Node(id)
	return ok && n.Aria
}

func (h *Hierarchy) drawable(id string) bool {
	n, ok := h.eng.Node(id)
	return ok && (n.Aria || n.Form)
}

func (h *Hierarchy) topOf(id string) (string, error) {
	if h.isAria(id) {
		return h.stumpOf(id), nil
	}
	up, _ := h.eng.Stored(id)
	if h.drawable(up) {
		return "", fmt.Errorf("arrange: %q is stored under %q, so it cannot be drawn at the top; draw it under another node", id, up)
	}
	return up, nil
}

func (h *Hierarchy) derivePromote(id string, levels int) ([]Move, int, error) {
	if _, ok := h.eng.Node(id); !ok {
		return nil, 0, fmt.Errorf("promote: no aria %q", id)
	}
	if levels <= 0 {
		return nil, 0, nil
	}
	o := newOverlay(h.eng)
	climbed := 0
	for ; climbed < levels; climbed++ {
		parent, ok := o.parent(id)
		if !ok || parent == "" || !h.isAria(parent) {
			break
		}
		grand, _ := o.parent(parent)
		if grand == id {
			break
		}
		o.set(id, grand)
		o.set(parent, id)
	}
	if climbed == 0 {
		return nil, 0, ErrAtTop
	}
	return o.moves(nil), climbed, nil
}

func (h *Hierarchy) deriveDemote(id, prefer string) ([]Move, string, error) {
	if _, ok := h.eng.Node(id); !ok {
		return nil, "", fmt.Errorf("demote: no aria %q", id)
	}
	under := h.demoteTarget(id, prefer)
	if under == "" {
		return nil, "", nil
	}
	parent, ok := h.eng.Drawn(id)
	if !ok || parent == "" {
		return nil, "", fmt.Errorf("demote: %q is a root", id)
	}
	o := newOverlay(h.eng)
	for _, kid := range h.livingChildren(id) {
		if kid != under {
			o.set(kid, under)
		}
	}
	o.set(under, parent)
	o.set(id, under)
	return o.moves(nil), under, nil
}

func (h *Hierarchy) deriveSeat(pred, succ string) ([]Move, error) {
	if pred == succ {
		return nil, fmt.Errorf("seat: %q cannot take its own place", pred)
	}
	if !h.isAria(pred) {
		return nil, fmt.Errorf("seat: no aria %q", pred)
	}
	if !h.isAria(succ) {
		return nil, fmt.Errorf("seat: no aria %q", succ)
	}
	parent, ok := h.eng.Drawn(pred)
	if parent == succ {
		return nil, nil
	}
	if !ok || parent == "" {
		return nil, fmt.Errorf("seat: %q is a root", pred)
	}
	if h.drawnBelow(pred, succ) {
		return nil, fmt.Errorf("seat: %q is drawn above %q, so it cannot take its place", succ, pred)
	}
	o := newOverlay(h.eng)
	for _, kid := range h.livingChildren(pred) {
		if kid != succ {
			o.set(kid, succ)
		}
	}
	o.set(succ, parent)
	o.set(pred, succ)
	return o.moves(nil), nil
}

func (h *Hierarchy) demoteTarget(id, prefer string) string {
	var kids []Node
	for _, k := range h.livingChildren(id) {
		n, ok := h.eng.Node(k)
		if !ok || !n.Aria {
			continue
		}
		if k == prefer {
			return k
		}
		kids = append(kids, n)
	}
	if len(kids) == 0 {
		return ""
	}
	sort.Slice(kids, func(i, j int) bool {
		if kids[i].BranchedLT != kids[j].BranchedLT {
			return kids[i].BranchedLT < kids[j].BranchedLT
		}
		return kids[i].ID < kids[j].ID
	})
	return kids[0].ID
}

func (h *Hierarchy) stumpOf(id string) string {
	seen := map[string]bool{}
	for !seen[id] {
		seen[id] = true
		n, ok := h.eng.Node(id)
		if !ok || !n.Aria {
			return id
		}
		id, _ = h.eng.Stored(id)
	}
	return ""
}

func (h *Hierarchy) deriveArrange(parents map[string]string, restore []string, storage bool) ([]Move, error) {
	for _, id := range restore {
		if !h.drawable(id) {
			return nil, fmt.Errorf("arrange: no aria or form %q", id)
		}
	}
	ids := make([]string, 0, len(parents))
	for id := range parents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	o := newOverlay(h.eng)
	trees := map[string]Tree{}
	over := maps.Clone(h.eng.Overrides())
	for _, id := range restore {
		up, _ := h.eng.Stored(id)
		o.set(id, up)
		delete(over, id)
	}
	for _, id := range ids {
		if !h.drawable(id) {
			return nil, fmt.Errorf("arrange: no aria or form %q", id)
		}
		parent := parents[id]
		explicit := parent != ""
		if !explicit {
			var err error
			if parent, err = h.topOf(id); err != nil {
				return nil, err
			}
		} else if parent == id || !h.drawable(parent) {
			return nil, fmt.Errorf("arrange: %q cannot be drawn under %q: not another aria or form", id, parent)
		}
		o.set(id, parent)
		over[id] = parent
		if storage && explicit {
			if up, _ := h.eng.Stored(id); up != parent {
				trees[id] = Storage
			}
		}
	}
	for _, id := range ids {
		if under, ok := drawnBelow(o.parent, id); ok {
			return nil, fmt.Errorf("trunk: %q cannot be drawn under %q, which is drawn under it", id, under)
		}
	}
	stale := make([]string, 0, len(over))
	for id := range over {
		if _, set := parents[id]; !set {
			stale = append(stale, id)
		}
	}
	sort.Strings(stale)
	for _, id := range stale {
		if _, ok := drawnBelow(o.parent, id); ok {
			up, _ := h.eng.Stored(id)
			o.set(id, up)
		}
	}
	return o.moves(trees), nil
}

func drawnBelow(parentOf func(string) (string, bool), id string) (string, bool) {
	first, _ := parentOf(id)
	seen := map[string]bool{}
	for at := first; at != "" && !seen[at]; {
		if at == id {
			return first, true
		}
		seen[at] = true
		at, _ = parentOf(at)
	}
	return "", false
}

func (h *Hierarchy) derivePlace(id, under string) ([]Move, error) {
	if _, ok := h.eng.Node(id); !ok {
		return nil, fmt.Errorf("place: no node %q", id)
	}
	if _, ok := h.eng.Node(under); !ok {
		return nil, fmt.Errorf("place: no node %q", under)
	}
	if len(h.livingChildren(id)) > 0 {
		return nil, fmt.Errorf("place: %q already has children; arrange it instead", id)
	}
	if _, drawn := h.eng.Overrides()[id]; drawn {
		return nil, fmt.Errorf("place: %q is already drawn elsewhere; arrange it instead", id)
	}
	if up, _ := h.eng.Stored(id); up == under {
		return nil, nil
	}
	from, _ := h.eng.Drawn(id)
	return []Move{{Node: id, From: from, To: under, Tree: Storage}}, nil
}

func (h *Hierarchy) deriveDelete(id string, recursive bool) ([]string, []Move, error) {
	if _, ok := h.eng.Node(id); !ok {
		return nil, nil, fmt.Errorf("no aria %q", id)
	}
	whole := h.eng.DeleteSet(id)
	taken := slices.DeleteFunc(slices.Clone(whole), func(t string) bool { return t != id && h.buried(t) })
	if len(taken) == 0 {
		taken = []string{id}
	}
	if !recursive && len(taken) > 1 {
		return nil, nil, HasChildren(id, len(taken)-1)
	}
	doomed := map[string]bool{id: true}
	for _, t := range whole {
		doomed[t] = true
	}
	orphans, err := h.eng.StorageOrphans(id)
	if err != nil {
		return nil, nil, err
	}
	orphans = h.living(orphans)
	for child, up := range h.eng.Overrides() {
		if !doomed[child] && doomed[up] && !h.buried(child) {
			orphans = append(orphans, child)
		}
	}
	return taken, h.rehome(orphans, doomed, newOverlay(h.eng)), nil
}

func (h *Hierarchy) rehome(orphans []string, doomed map[string]bool, tree *overlay) []Move {
	orphans = slices.Compact(slices.Sorted(slices.Values(orphans)))
	moves := make([]Move, 0, len(orphans))
	for _, orphan := range orphans {
		from, _ := h.eng.Drawn(orphan)
		to := from
		if doomed[from] || !h.fits(orphan, from) {
			to = h.home(orphan, doomed, tree)
		}
		tree.set(orphan, to)
		moves = append(moves, Move{Node: orphan, From: from, To: to, Tree: Drawn, Rehome: true})
	}
	return moves
}

func (h *Hierarchy) derivePurgeOf(id string, group []string) ([]string, []Move, error) {
	if _, ok := h.eng.Node(id); !ok {
		return nil, nil, fmt.Errorf("no aria %q", id)
	}
	if _, err := h.eng.StorageOrphans(id); err != nil {
		return nil, nil, err
	}
	doomed := map[string]bool{id: true}
	taken := []string{id}
	for _, n := range slices.Sorted(slices.Values(group)) {
		if _, here := h.eng.Node(n); here && !doomed[n] && !h.buried(n) {
			doomed[n] = true
			taken = append(taken, n)
		}
	}
	tree := newOverlay(h.eng)
	var moves []Move
	for _, n := range taken[1:] {
		if up, _ := h.eng.Drawn(n); !doomed[up] {
			tree.set(n, id)
			moves = append(moves, Move{Node: n, From: up, To: id, Tree: Drawn, Rehome: true, Lift: true})
		}
	}
	var living []string
	for _, n := range taken {
		for _, kid := range h.livingChildren(n) {
			if !doomed[kid] {
				living = append(living, kid)
			}
		}
	}
	for _, m := range h.rehome(living, doomed, tree) {
		m.Lift = true
		moves = append(moves, m)
	}
	left, err := h.eng.Survivors(taken)
	if err != nil {
		return nil, nil, err
	}
	orphans := slices.DeleteFunc(h.living(left), func(orphan string) bool {
		return doomed[orphan] || slices.Contains(living, orphan)
	})
	return taken, append(moves, h.rehome(orphans, doomed, tree)...), nil
}

func (h *Hierarchy) deriveLift(op Op, id string, recursive bool) ([]string, []Move, error) {
	if op != Kill && op != Reap {
		return nil, nil, fmt.Errorf("hierarchy: %s lifts no children", op)
	}
	if recursive {
		return nil, nil, ErrLiftRecursive
	}
	if _, ok := h.eng.Node(id); !ok {
		return nil, nil, fmt.Errorf("no aria %q", id)
	}
	parent, _ := h.eng.Drawn(id)
	kids := slices.Clone(h.livingChildren(id))
	sort.Strings(kids)
	var moves []Move
	tree := newOverlay(h.eng)
	for _, kid := range kids {
		to := parent
		if to == "" {
			to = h.stumpOf(kid)
		}
		tree.set(kid, to)
		moves = append(moves, Move{Node: kid, From: id, To: to, Tree: Drawn, Lift: true})
	}
	if op == Kill {
		left, err := h.eng.Survivors([]string{id})
		if err != nil {
			return nil, nil, err
		}
		orphans := slices.DeleteFunc(h.living(left), func(orphan string) bool {
			return slices.Contains(kids, orphan)
		})
		moves = append(moves, h.rehome(orphans, map[string]bool{id: true}, tree)...)
	}
	return []string{id}, moves, nil
}

func (h *Hierarchy) placing(p Plan, mine map[string]bool, then func() error) error {
	before := h.eng.Overrides()
	var moves []Move
	set, remove := map[string]string{}, []string(nil)
	for _, m := range p.Moves {
		up, _ := h.eng.Stored(m.Node)
		if m.To == "" || m.Lift && m.To == up {
			remove = append(remove, m.Node)
		} else {
			set[m.Node] = m.To
		}
		moves = append(moves, m)
	}
	if len(moves) > 0 {
		if err := h.write(set, remove, moves, &p.Version, mine); err != nil {
			return fmt.Errorf("placing who stays when %s goes: %w", p.Node, err)
		}
	}
	err := then()
	var partly *PartlyGoneError
	if err == nil || len(moves) == 0 || errors.As(err, &partly) && slices.Contains(partly.Gone, p.Node) {
		return err
	}
	if uerr := h.putBack(moves, before, mine); uerr != nil {
		return errors.Join(err, fmt.Errorf("putting back who stood under %s: %v", p.Node, uerr))
	}
	return err
}

func (h *Hierarchy) putBack(moves []Move, before map[string]string, mine map[string]bool) error {
	_, err := h.settled(context.Background(), func() (Plan, error) {
		at := h.Version()
		set, remove := map[string]string{}, []string(nil)
		var back []Move
		for _, m := range moves {
			was, drawn := before[m.Node]
			up := was
			if !drawn {
				up, _ = h.eng.Stored(m.Node)
			}
			if h.doomed(up) || h.drawnBelow(up, m.Node) {
				continue
			}
			if drawn {
				set[m.Node] = was
			} else {
				remove = append(remove, m.Node)
			}
			back = append(back, Move{Node: m.Node, From: m.To, To: m.From, Tree: Drawn})
		}
		if len(back) == 0 {
			return Plan{}, nil
		}
		return Plan{}, h.write(set, remove, back, &at, mine)
	})
	return err
}

func (h *Hierarchy) write(set map[string]string, remove []string, moves []Move, on *Version, mine map[string]bool) error {
	landed := false
	err := h.eng.WriteDrawn(set, remove, on, func() error {
		for _, m := range moves {
			if err := h.claims.busy(mine, m.Node, m.To); err != nil {
				return err
			}
			if _, here := h.eng.Node(m.To); m.ToReceiver && (!here || h.takesNobody(m.To)) {
				return fmt.Errorf("%w: %s is gone", ErrOvertaken, m.To)
			}
			if _, here := h.eng.Node(m.Node); !here {
				return fmt.Errorf("%w: %s is gone", ErrOvertaken, m.Node)
			}
		}
		h.moved(moves)
		landed = true
		return nil
	})
	if err != nil && landed {
		h.moved(reversed(moves))
	}
	return err
}

func reversed(moves []Move) []Move {
	out := slices.Clone(moves)
	slices.Reverse(out)
	for i := range out {
		out[i].From, out[i].To = out[i].To, out[i].From
	}
	return out
}

func (h *Hierarchy) deriveDepart(root string) ([]string, []Move, error) {
	if _, ok := h.eng.Node(root); !ok {
		return nil, nil, fmt.Errorf("depart: no node %q", root)
	}
	component, err := h.eng.Component(root)
	if err != nil {
		return nil, nil, fmt.Errorf("depart %s: %w", root, err)
	}
	var ids []string
	gone := make(map[string]bool, len(component))
	for _, id := range component {
		if _, ok := h.eng.Node(id); ok {
			ids = append(ids, id)
			gone[id] = true
		}
	}
	var left []string
	for child, up := range h.eng.Overrides() {
		if !gone[child] && gone[up] {
			left = append(left, child)
		}
	}
	return ids, h.rehome(left, gone, newOverlay(h.eng)), nil
}

func (h *Hierarchy) forgetDeparted(p Plan) error {
	gone := make(map[string]bool, len(p.Delete))
	for _, id := range p.Delete {
		gone[id] = true
	}
	home := make(map[string]bool, len(p.Moves))
	for _, m := range p.Moves {
		up, _ := h.eng.Stored(m.Node)
		home[m.Node] = m.To == up
	}
	var remove []string
	for child, up := range h.eng.Overrides() {
		if gone[child] || gone[up] || home[child] {
			remove = append(remove, child)
		}
	}
	if len(remove) == 0 {
		return nil
	}
	sort.Strings(remove)
	return h.eng.WriteDrawn(nil, remove, nil, nil)
}

func (h *Hierarchy) home(id string, doomed map[string]bool, tree *overlay) string {
	seen := map[string]bool{id: true}
	for up, ok := h.eng.Stored(id); ok && up != "" && !seen[up]; up, ok = h.eng.Stored(up) {
		seen[up] = true
		if doomed[up] || h.takesNobody(up) || !h.isAria(up) || standsBelow(tree.parent, up, id) {
			continue
		}
		if h.fits(id, up) {
			return up
		}
	}
	return h.topAbove(id, doomed, tree)
}

func (h *Hierarchy) topAbove(id string, doomed map[string]bool, tree *overlay) string {
	_, stay := h.eng.Placement(id)
	seen := map[string]bool{id: true}
	for up, _ := h.eng.Stored(id); up != "" && !seen[up]; up, _ = h.eng.Stored(up) {
		seen[up] = true
		_, ends := h.eng.Placement(up)
		if !h.isAria(up) && !doomed[up] && !h.takesNobody(up) && outlasts(ends, stay) && !standsBelow(tree.parent, up, id) {
			return up
		}
	}
	return ""
}

func (h *Hierarchy) fits(id, under string) bool {
	return Move{Node: id, To: under, ToFigaro: h.isAria(under)}.Fits(h.eng.Placement)
}

func (m Move) Fits(placement func(string) (string, int64)) bool {
	if !m.ToFigaro {
		return true
	}
	zone, deadline := placement(m.Node)
	uz, ud := placement(m.To)
	return uz == zone && outlasts(ud, deadline)
}

func UnreadZone(id string) string { return "unread " + id }

func EndsByDisuse(deadline int64) int64 { return -deadline }

func outlasts(place, stay int64) bool {
	endsByDisuse := stay < 0
	return place == 0 || endsByDisuse || stay != 0 && max(place, -place) >= stay
}

func (h *Hierarchy) commit(p Plan, mine map[string]bool) (Plan, error) {
	if p.Op.Deletes() {
		return p, h.placing(p, mine, func() error {
			homes := map[string]string{}
			for _, m := range p.Moves {
				homes[m.Node] = m.To
			}
			return h.eng.Remove(p.Node, p.Recursive || p.Op == Sweep || p.Op == Purge, p.Delete, homes, p.FormAt)
		})
	}
	return h.move(p, mine)
}

func (h *Hierarchy) move(p Plan, mine map[string]bool) (Plan, error) {
	p.Moves = slices.Clone(p.Moves)
	before := h.eng.Overrides()
	set, remove := map[string]string{}, []string(nil)
	for _, m := range p.Moves {
		up, _ := h.eng.Stored(m.Node)
		switch {
		case p.Op == Place && m.Tree == Storage:
		case m.To == up:
			remove = append(remove, m.Node)
		default:
			set[m.Node] = m.To
		}
	}
	if len(p.Moves) == 0 {
		return p, nil
	}
	if err := h.write(set, remove, p.Moves, &p.Version, mine); err != nil {
		return p, err
	}
	var kept, moved []string
	for i := range p.Moves {
		m := &p.Moves[i]
		if m.Tree != Storage {
			continue
		}
		err := h.eng.MoveStorage(m.Node, m.To)
		switch {
		case errors.Is(err, ErrStorageRefused):
			m.Tree = Drawn
			kept = append(kept, m.Node)
		case err != nil:
			if uerr := h.putBack(p.Moves, before, mine); uerr != nil {
				err = fmt.Errorf("%w; and its edge stays: %v", err, uerr)
			}
			return p, err
		default:
			moved = append(moved, m.Node)
		}
	}
	if p.Op == Place && len(kept) > 0 {
		return p, h.eng.WriteDrawn(map[string]string{p.Node: p.To}, nil, nil, nil)
	}
	if p.Op != Place && len(moved) > 0 {
		return p, h.eng.WriteDrawn(nil, moved, nil, nil)
	}
	return p, nil
}
