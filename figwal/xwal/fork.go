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

func (t *Trunks) ForkTail(trunk string, opts ...SpawnOption) (string, error) {
	headKey, ok := t.idx.Head(trunk)
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownTrunk, trunk)
	}
	return t.bear(birthPlan{parent: headKey, kind: "conversation", mintTrunk: true, sc: spawnConfigOf(opts)})
}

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

func (t *Trunks) channelBases(node string, at uint64) (map[string]forkBase, error) {
	x, err := t.openHotTopology(node)
	if err != nil {
		return nil, err
	}
	if err := x.OpenChannel(x.main); err != nil {
		x.Close()
		return nil, err
	}
	gens := map[string]uint64{}
	for _, name := range x.channels().order {
		if ch := x.channel(name); ch != nil && ch.dir != "" {
			gens[name] = discardGeneration(ch.dir).Load()
		}
	}
	tailFork := at == 0
	if durable := durableTail(x, x.main, mainTail(x)); tailFork || at > durable {
		at = durable
	}
	out := map[string]forkBase{}
	for _, c := range x.Channels() {
		if c.Err != nil && x.channel(c.Name).holdsTheOnlyCopy(t.main, t.cfg.Derived) {
			x.Close()
			return nil, c.Err
		}
		if c.Err != nil || c.Absent {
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
			cur, cerr := x.CursorAt(at, c.Name)
			if cerr != nil {
				x.Close()
				return nil, cerr
			}
			base = cur + 1
			if base > c.Last+1 {
				base = c.Last + 1
			}
		default:
			lt, ok, lerr := x.channel(c.Name).lookupAtOrBelow(at)
			if lerr != nil {
				x.Close()
				return nil, lerr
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
			base = c.First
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

func (t *Trunks) ForkAt(trunk string, atMainLT uint64, opts ...SpawnOption) (string, error) {
	branch, err := t.headKey(trunk)
	if err != nil {
		return "", err
	}
	x, err := t.openHotTopology(branch)
	if err != nil {
		return "", err
	}
	if err := x.OpenChannel(x.main); err != nil {
		x.Close()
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

func (t *Trunks) SpawnChildKind(parent TrunkID, kind string, opts ...SpawnOption) (TrunkID, error) {
	t.mu.RLock()
	nodeKey, ok := t.anchorOf(parent)
	t.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownTrunk, parent)
	}
	return t.bear(birthPlan{parent: nodeKey, kind: kind, mintTrunk: true, sc: spawnConfigOf(opts)})
}

func (t *Trunks) SpawnUnderRoot() (TrunkID, error) {
	return t.SpawnUnderRootKind("conversation")
}

func (t *Trunks) SpawnUnderRootKind(kind string, opts ...SpawnOption) (TrunkID, error) {
	return t.bear(birthPlan{kind: kind, mintTrunk: true, sc: spawnConfigOf(opts)})
}

const forkTurnName = ".forkturn"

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

func (x *XWAL) ChannelIndexAt(name string, at uint64) (uint64, error) {
	ch := x.channel(name)
	if ch == nil || at == 0 {
		return 0, nil
	}
	if ch.unkeyed {
		return x.CursorAt(at, name)
	}
	idx, _, err := ch.lookupAtOrBelow(at)
	return idx, err
}
