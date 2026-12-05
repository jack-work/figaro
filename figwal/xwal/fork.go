package xwal

import (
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

// ForkTail mints a sibling sharing the trunk's whole present.
func (t *Trunks) ForkTail(trunk string, opts ...SpawnOption) (string, error) {
	headKey, ok := t.idx.Head(trunk)
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	return t.bear(birthPlan{parent: headKey, kind: "conversation", mintTrunk: true, sc: spawnConfigOf(opts)})
}

// forkFlatNamed is a birth with a caller-chosen node name (stumps), made
// under the caller's exclusive tree lock.
func (t *Trunks) forkFlatNamed(parentKey, name, kind string) error {
	if t.removalPending(name) {
		t.drainRemovals()
		if t.removalPending(name) {
			return fmt.Errorf("xwal: node %q is still being removed; a head still reads it", name)
		}
	}
	bases, err := t.channelBases(parentKey, 0)
	if err != nil {
		return err
	}
	written, err := t.writeChannelForks(name, plainBases(bases))
	if err != nil {
		return err
	}
	if err := t.syncBirthForks(name); err != nil {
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
func (t *Trunks) channelBases(node string, at uint64) (map[string]forkBase, error) {
	x, err := t.openHotTopology(node)
	if err != nil {
		return nil, err
	}
	gens := map[string]uint64{}
	for _, name := range x.channels().order {
		if ch := x.channel(name); ch != nil && ch.dir != "" {
			gens[name] = discardGeneration(ch.dir).Load()
		}
	}
	// A tail fork means "everything as it stands now", which for an unkeyed
	// channel includes records written since the last turn. An interior fork
	// means "as of turn N", which is what N's cursor stamp says.
	tailFork := at == 0
	if durable := durableTail(x, x.main, mainTail(x)); tailFork || at > durable {
		at = durable
	}
	out := map[string]forkBase{}
	for _, c := range x.Channels() {
		if c.Absent {
			continue
		}
		c.Last = durableTail(x, c.Name, c.Last)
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
				return nil, cerr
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
				return nil, lerr // a failed lookup is not "found nothing"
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
		out[c.Name] = forkBase{base: base, dir: x.channel(c.Name).dir, gen: gens[c.Name]}
	}
	x.Close()
	return out, nil
}

func durableTail(x *XWAL, name string, last uint64) uint64 {
	ch := x.channel(name)
	if ch == nil || ch.opened() == nil {
		return last
	}
	if d := x.DurableThrough(name); d < last {
		return d
	}
	return last
}

// ForkAt shares [1..atMainLT] and creates an empty alternative trunk
// diverging at atMainLT+1; the original keeps its id and its suffix. At or
// past the tail it degenerates to a tail fork. A point the trunk inherited
// forks the ancestor that owns it, in place.
func (t *Trunks) ForkAt(trunk string, atMainLT uint64, opts ...SpawnOption) (string, error) {
	branch, err := t.headKey(trunk)
	if err != nil {
		return "", err
	}
	x, err := t.openHotTopology(branch)
	if err != nil {
		return "", err
	}
	tail := mainTail(x)
	ownFirst := ownFirstIdx(x)
	x.Close()
	sc := spawnConfigOf(opts)
	if atMainLT == 0 || atMainLT >= tail {
		return t.bear(birthPlan{parent: branch, kind: "conversation", mintTrunk: true, sc: sc})
	}
	parent := branch
	if atMainLT < ownFirst {
		if parent, err = t.ownerOf(branch, atMainLT); err != nil {
			return "", err
		}
	}
	return t.bear(birthPlan{parent: parent, at: atMainLT, kind: "conversation", mintTrunk: true, sc: sc})
}

// SpawnChildKind: the parent is not written, not frozen, and stays
// appendable; a fork snapshots the parent's channels at their bases and later
// parent appends belong to the parent alone.
func (t *Trunks) SpawnChildKind(parent TrunkID, kind string, opts ...SpawnOption) (TrunkID, error) {
	t.mu.RLock()
	nodeKey, ok := t.anchorOf(parent)
	t.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownTrunk, parent)
	}
	return t.bear(birthPlan{parent: nodeKey, kind: kind, mintTrunk: true, sc: spawnConfigOf(opts)})
}

// SpawnUnderRoot mints a top-level trunk with no stump.
func (t *Trunks) SpawnUnderRoot() (TrunkID, error) {
	return t.SpawnUnderRootKind("conversation")
}

// SpawnUnderRootKind: the kind lands in the node marker, is immutable from
// then on (a fork never converts), and is what listings discriminate by.
func (t *Trunks) SpawnUnderRootKind(kind string, opts ...SpawnOption) (TrunkID, error) {
	return t.bear(birthPlan{kind: kind, mintTrunk: true, sc: spawnConfigOf(opts)})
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
