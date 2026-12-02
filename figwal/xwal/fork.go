package xwal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jack-work/figaro/figwal/disk"
)

func (t *Trunks) readForkBase(key string) (uint64, error) {
	dir := t.irDir(key)
	if _, err := os.Stat(filepath.Join(dir, ".fork")); err != nil {
		return 0, err
	}
	return disk.ForkBaseOf(dir)
}

var errForkBaseMoved = errors.New("xwal: the parent discarded records under the fork base")

const forkAttemptsUnlocked = 2

// ForkTail mints a sibling sharing the trunk's whole present.
func (t *Trunks) ForkTail(trunk string, opts ...SpawnOption) (string, error) {
	return t.forkRetrying(trunk, 0, spawnConfigOf(opts))
}

var errForkNeedsTheLineage = errors.New("xwal: a fork at a point an ancestor owns takes the lineage lock")

func (t *Trunks) forkRetrying(trunk string, at uint64, sc spawnConfig) (string, error) {
	for range forkAttemptsUnlocked {
		id, err := t.forkHoldingLineageForTheRead(trunk, at, sc)
		if errors.Is(err, errForkNeedsTheLineage) {
			break
		}
		if !errors.Is(err, errForkBaseMoved) {
			return id, err
		}
	}
	return t.forkAtLocked(trunk, at, sc)
}

func (t *Trunks) forkHoldingLineageForTheRead(trunk string, at uint64, sc spawnConfig) (string, error) {
	headKey, snap, endMutation, err := t.readForkBases(trunk, at)
	if err != nil {
		return "", err
	}
	defer endMutation()
	return t.forkFlatFrom(headKey, snap, "conversation", true, sc)
}

func (t *Trunks) readForkBases(trunk string, at uint64) (string, forkSnapshot, func(), error) {
	unlockLineage := t.lockLineage(trunk)
	defer unlockLineage()
	endMutation, err := t.beginSpawn()
	if err != nil {
		return "", forkSnapshot{}, nil, err
	}
	headKey, snap, err := t.forkBasesOf(trunk, at)
	if err != nil {
		endMutation()
		return "", forkSnapshot{}, nil, err
	}
	return headKey, snap, endMutation, nil
}

func (t *Trunks) forkBasesOf(trunk string, at uint64) (string, forkSnapshot, error) {
	headKey, ok := t.idx.Head(trunk)
	if !ok {
		return "", forkSnapshot{}, fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	if at > 0 {
		tail, ownFirst, err := t.mainSpan(headKey)
		if err != nil {
			return "", forkSnapshot{}, err
		}
		if at >= tail {
			at = 0
		} else if at < ownFirst {
			return "", forkSnapshot{}, errForkNeedsTheLineage
		}
	}
	snap, err := t.channelBases(headKey, at)
	return headKey, snap, err
}

func (t *Trunks) forkTailLocked(trunk string, sc spawnConfig) (string, error) {
	headKey, ok := t.idx.Head(trunk)
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	return t.forkFlat(headKey, "conversation", true, sc)
}

// forkFlat mints a depth-1 sibling sharing the parent prefix. Nothing the
// parent owns is written: no freeze, no continuation, no rehome.
func (t *Trunks) forkFlat(parentKey, kind string, mintTrunk bool, sc spawnConfig) (string, error) {
	snap, err := t.channelBases(parentKey, 0)
	if err != nil {
		return "", err
	}
	return t.forkFlatFrom(parentKey, snap, kind, mintTrunk, sc)
}

func (t *Trunks) forkFlatFrom(parentKey string, snap forkSnapshot, kind string, mintTrunk bool, sc spawnConfig) (string, error) {
	if err := t.commitNodeDir(parentKey); err != nil {
		return "", err
	}
	if err := t.syncLoadedHead(parentKey); err != nil {
		return "", fmt.Errorf("xwal: refusing create, hot flush failing: %w", err)
	}
	if err := t.refuseMovedBases(parentKey, snap); err != nil {
		return "", err
	}
	child, err := t.mintNode()
	if err != nil {
		return "", err
	}
	var trunk string
	if mintTrunk {
		trunk = t.mintTrunk(kind)
	}
	written, err := t.writeChannelForks(child, snap.bases)
	if err != nil {
		return "", err
	}
	// One marker, written last: it is the commit point. Writing lineage and
	// trunk id as a pair left a node with one and not the other after a crash.
	if err := t.commitNode(child, nodeMarker{from: parentKey, kind: kind, trunk: trunk, bases: written}, sc); err != nil {
		return "", err
	}
	t.birthStep("marker")
	t.idx.SpawnFlat(parentKey, child, trunk, kind)
	t.birthStep("published")
	if !mintTrunk {
		return child, nil
	}
	return trunk, nil
}

func (t *Trunks) flushedBasesOf(parentKey string) (forkSnapshot, error) {
	for range forkAttemptsUnlocked {
		snap, err := t.channelBases(parentKey, 0)
		if err != nil {
			return forkSnapshot{}, err
		}
		if err := t.syncLoadedHead(parentKey); err != nil {
			return forkSnapshot{}, fmt.Errorf("xwal: refusing create, hot flush failing: %w", err)
		}
		err = t.refuseMovedBases(parentKey, snap)
		if !errors.Is(err, errForkBaseMoved) {
			return snap, err
		}
	}
	return forkSnapshot{}, errForkBaseMoved
}

// forkFlatNamed is forkFlat with a caller-chosen node name (stumps).
func (t *Trunks) forkFlatNamed(parentKey, name, kind string) error {
	if t.removalPending(name) {
		t.drainRemovals()
		if t.removalPending(name) {
			return fmt.Errorf("xwal: node %q is still being removed; a head still reads it", name)
		}
	}
	snap, err := t.flushedBasesOf(parentKey)
	if err != nil {
		return err
	}
	written, err := t.writeChannelForks(name, snap.bases)
	if err != nil {
		return err
	}
	if err := writeNodeMarker(t.irDir(name), nodeMarker{from: parentKey, kind: kind, bases: written}); err != nil {
		return err
	}
	t.idx.SpawnFlat(parentKey, name, "", kind)
	return nil
}

// channelBases is the fork base for every channel of node, sharing main
// [1..at]. ONE rule for tail and interior forks alike: main starts at at+1,
// and a related channel inherits only what is keyed at or below at, never
// past what the parent itself exposes, never below where its segments start.
type forkSnapshot struct {
	bases    map[string]uint64
	discards map[string]uint64
}

func (t *Trunks) channelBases(node string, at uint64) (forkSnapshot, error) {
	x, err := t.openHotTopology(node)
	if err != nil {
		return forkSnapshot{}, err
	}
	// A tail fork means "everything as it stands now", which for an unkeyed
	// channel includes records written since the last turn. An interior fork
	// means "as of turn N", which is what N's cursor stamp says.
	tailFork := at == 0
	if tailFork {
		at = mainTail(x)
	}
	out := map[string]uint64{}
	discards := map[string]uint64{}
	for _, c := range x.Channels() {
		if c.Absent {
			continue
		}
		var base uint64
		switch {
		case c.Name == t.main:
			base = at + 1
		case x.channel(c.Name).unkeyed && tailFork:
			base = c.Last + 1
		case x.channel(c.Name).unkeyed:
			// An unkeyed channel carries no main LT; the main record at the
			// fork point recorded where it stood, and that stamp is the boundary.
			cur, cerr := x.CursorAt(at, c.Name)
			if cerr != nil {
				x.Close()
				return forkSnapshot{}, cerr
			}
			base = cur + 1
			// Same ceiling as the keyed branch: a cursor is data on disk and can
			// name a position the parent does not have, and a base above the
			// parent's tail leaves the child numbering over a hole in its prefix.
			if base > c.Last+1 {
				base = c.Last + 1
			}
		default:
			lt, ok, lerr := x.channel(c.Name).lookupAtOrBelow(at)
			if lerr != nil {
				x.Close()
				return forkSnapshot{}, lerr // a failed lookup is not "found nothing"
			}
			if !ok {
				lt = 0
			}
			base = lt + 1
			if base > c.Last+1 {
				base = c.Last + 1
			}
		}
		if base < c.First {
			base = c.First // channel empty here; inherit from the ancestor
		}
		out[c.Name] = base
		if l := x.channel(c.Name).opened(); l != nil {
			discards[c.Name] = l.Discards()
		}
	}
	x.Close()
	return forkSnapshot{bases: out, discards: discards}, nil
}

func (t *Trunks) refuseMovedBases(node string, snap forkSnapshot) error {
	x, err := t.openHotTopology(node)
	if err != nil {
		return err
	}
	defer x.Close()
	for _, c := range x.Channels() {
		base, ok := snap.bases[c.Name]
		if !ok || c.Absent {
			continue
		}
		if c.Err != nil {
			return c.Err
		}
		if base > c.Last+1 {
			return errForkBaseMoved
		}
		if l := x.channel(c.Name).opened(); l != nil && l.Discards() != snap.discards[c.Name] {
			return errForkBaseMoved
		}
	}
	return nil
}

// ForkAt shares [1..atMainLT] and creates an empty alternative trunk
// diverging at atMainLT+1; the original keeps its id and its suffix. At or
// past the tail it degenerates to a tail fork.
func (t *Trunks) ForkAt(trunk string, atMainLT uint64, opts ...SpawnOption) (string, error) {
	return t.forkRetrying(trunk, atMainLT, spawnConfigOf(opts))
}

func (t *Trunks) forkAtLocked(trunk string, atMainLT uint64, sc spawnConfig) (string, error) {
	unlockLineage := t.lockLineage(trunk)
	defer unlockLineage()
	endMutation, err := t.beginSpawn()
	if err != nil {
		return "", err
	}
	defer endMutation()
	branch, err := t.headKey(trunk)
	if err != nil {
		return "", err
	}
	tail, ownFirst, err := t.mainSpan(branch)
	if err != nil {
		return "", err
	}
	if atMainLT == 0 || atMainLT >= tail {
		return t.forkTailLocked(trunk, sc)
	}
	if atMainLT < ownFirst {
		// Flat: fork the ancestor that owns atMainLT, in place.
		t.retireRootHotPreservingValidation()
		owner, oerr := t.ownerOf(branch, atMainLT)
		if oerr != nil {
			return "", oerr
		}
		return t.forkFlatAt(owner, atMainLT, sc)
	}
	return t.forkFlatAt(branch, atMainLT, sc)
}

func (t *Trunks) mainSpan(node string) (tail, ownFirst uint64, err error) {
	x, err := t.openHotTopology(node)
	if err != nil {
		return 0, 0, err
	}
	defer x.Close()
	return mainTail(x), ownFirstIdx(x), nil
}

// forkFlatAt is forkFlat sharing a prefix that ends at an interior main LT.
// Related channels share up to their last entry keyed at or below it.
func (t *Trunks) forkFlatAt(parentKey string, atMainLT uint64, sc spawnConfig) (string, error) {
	snap, err := t.channelBases(parentKey, atMainLT)
	if err != nil {
		return "", err
	}
	return t.forkFlatFrom(parentKey, snap, "conversation", true, sc)
}

// SpawnChildKind: the parent is not written, not frozen, and stays
// appendable; a fork snapshots the parent's channels at their bases and later
// parent appends belong to the parent alone.
func (t *Trunks) SpawnChildKind(parent TrunkID, kind string, opts ...SpawnOption) (TrunkID, error) {
	endMutation, err := t.beginSpawn()
	if err != nil {
		return "", err
	}
	defer endMutation()
	nodeKey, ok := t.anchorOf(parent)
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownTrunk, parent)
	}
	return t.forkFlat(nodeKey, kind, true, spawnConfigOf(opts))
}

// SpawnUnderRoot mints a top-level trunk with no stump.
func (t *Trunks) SpawnUnderRoot() (TrunkID, error) {
	return t.SpawnUnderRootKind("conversation")
}

// SpawnUnderRootKind: the kind lands in the node marker, is immutable from
// then on (a fork never converts), and is what listings discriminate by.
func (t *Trunks) SpawnUnderRootKind(kind string, opts ...SpawnOption) (TrunkID, error) {
	endMutation, err := t.beginSpawn()
	if err != nil {
		return "", err
	}
	defer endMutation()
	return t.forkFlat("", kind, true, spawnConfigOf(opts))
}

// forkTurnName is a derived sidecar beside .fork: self-validating (it names
// the base it is true of) and self-healing (absent, torn or stale, it is not
// believed). It is not part of .fork because .fork is load-bearing for
// opening the store.
const forkTurnName = ".forkturn"

// forkTurnOf reads a node's recorded base turn, if one was recorded for the
// base the node has now.
func (t *Trunks) forkTurnOf(key string, base uint64) (turn uint64, known, exact bool) {
	b, err := os.ReadFile(filepath.Join(t.irDir(key), forkTurnName))
	if err != nil {
		return 0, false, false
	}
	var gotBase, gotTurn bool
	var recBase uint64
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "base":
			n, perr := strconv.ParseUint(v, 10, 64)
			recBase, gotBase = n, perr == nil
		case "turn":
			n, perr := strconv.ParseUint(v, 10, 64)
			turn, gotTurn = n, perr == nil
		case "exact":
			exact = v == "true"
		}
	}
	if !gotBase || !gotTurn || recBase != base {
		return 0, false, false
	}
	return turn, true, exact
}

// SetBranchedTurn records the turn a trunk's fork base falls in, in the
// parent's turn space. base must be the base on disk now: a topology change
// that moved it must not inherit the number. The write is atomic and
// deliberately not synced: a lost sidecar is recomputed.
func (t *Trunks) SetBranchedTurn(trunk string, base, turn uint64, exact bool) error {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return err
	}
	defer endRead()
	key, ok := t.idx.Head(trunk)
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	if have := t.forkBaseOf(key); have != base {
		return fmt.Errorf("xwal: %s forks at LT %d, not %d: refusing to record its turn", trunk, have, base)
	}
	dir := t.irDir(key)
	f, err := os.CreateTemp(dir, "."+forkTurnName+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := fmt.Fprintf(f, "base=%d\nturn=%d\nexact=%t\n", base, turn, exact); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, forkTurnName)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (t *Trunks) forkBaseOf(key string) uint64 {
	base, _ := disk.ForkBaseOf(t.irDir(key))
	return base
}
