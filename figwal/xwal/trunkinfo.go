package xwal

import (
	"fmt"
	"slices"
)

func (t *Trunks) ownerOf(node string, atMainLT uint64) (string, error) {
	for hops := t.idx.Len(); node != ""; node = t.idx.ParentOf(node) {
		if hops--; hops < 0 {
			return "", fmt.Errorf("xwal: lineage cycle below %q", node)
		}
		if err := t.Known(node); err != nil {
			return "", err
		}
		fb, err := t.readForkBase(node)
		if err != nil {
			return "", err
		}
		if fb <= atMainLT {
			return node, nil
		}
	}
	return "", nil
}

type Owner struct {
	Trunk  TrunkID
	Stump  string
	IsRoot bool
}

func (t *Trunks) Owner(trunk TrunkID, atMainLT uint64) (Owner, error) {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return Owner{}, err
	}
	defer endRead()
	branch, err := t.headKey(trunk)
	if err != nil {
		return Owner{}, err
	}
	ob, err := t.ownerOf(branch, atMainLT)
	if err != nil {
		return Owner{}, err
	}
	n := t.node(ob)
	if n == nil {
		return Owner{}, fmt.Errorf("xwal: no owner node for main-LT %d on trunk %q", atMainLT, trunk)
	}
	return Owner{Trunk: n.Trunk, Stump: stumpName(ob, n), IsRoot: n.IsRoot}, nil
}

func (t *Trunks) anchorOf(trunk TrunkID) (string, bool) {
	if k, ok := t.idx.Head(trunk); ok {
		return k, true
	}
	for k, n := range t.idx.All() {
		if n.Trunk == trunk {
			return k, true
		}
	}
	return "", false
}

type TrunkInfo struct {
	ID                string
	Head              []string
	Parent            string
	Stump             string
	Kind              string
	BranchedLT        uint64
	BranchedTurn      uint64
	BranchedTurnKnown bool
	BranchedTurnExact bool
	Tip               uint64
}

func (t *Trunks) List() []TrunkInfo {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return nil
	}
	defer endRead()
	ids := t.idx.LiveTrunks()
	out := make([]TrunkInfo, 0, len(ids))
	for _, id := range ids {
		unlockLineage := t.lockLineage(id)
		key := t.head(id)
		ti := TrunkInfo{ID: id, Head: []string{key}}
		if n := t.node(key); n != nil {
			ti.Kind = n.Kind
		}
		ti.Parent, ti.Stump, ti.BranchedLT = t.lineage(id)
		if x, err := t.openHotTopology(key); err == nil {
			ti.Tip = mainTail(x)
			x.Close()
		}
		unlockLineage()
		out = append(out, ti)
	}
	return out
}

func (t *Trunks) lineage(trunk string) (parent, stump string, bl uint64) {
	head := t.head(trunk)
	n := t.node(head)
	if n == nil || n.IsRoot {
		return "", "", 0
	}
	p := t.node(n.From)
	if p == nil {
		return "", "", 0
	}
	return p.Trunk, stumpName(n.From, p), t.forkBaseOf(head)
}

func (t *Trunks) InfoLight(id string) (TrunkInfo, bool) {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return TrunkInfo{}, false
	}
	defer endRead()
	key, ok := t.idx.Head(id)
	if !ok {
		return TrunkInfo{}, false
	}
	ti := TrunkInfo{ID: id, Head: []string{key}}
	if n := t.node(key); n != nil {
		ti.Kind = n.Kind
	}
	ti.Parent, ti.Stump, ti.BranchedLT = t.lineage(id)
	if ti.BranchedLT > 0 {
		ti.BranchedTurn, ti.BranchedTurnKnown, ti.BranchedTurnExact = t.forkTurnOf(key, ti.BranchedLT)
	}
	return ti, true
}

func (t *Trunks) ListLight() []TrunkInfo {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return nil
	}
	defer endRead()
	ids := t.idx.LiveTrunks()
	out := make([]TrunkInfo, 0, len(ids))
	for _, id := range ids {
		out = append(out, t.lightInfo(id, t.head(id)))
	}
	return out
}

func (t *Trunks) lightInfo(id, key string) TrunkInfo {
	ti := TrunkInfo{ID: id, Head: []string{key}}
	if n := t.node(key); n != nil {
		ti.Kind = n.Kind
	}
	ti.Parent, ti.Stump, ti.BranchedLT = t.lineage(id)
	return ti
}

func (t *Trunks) ListLightSince(prev []TrunkInfo, since uint64) (infos []TrunkInfo, exactAt uint64, walkedAll bool) {
	d, ok := t.idx.ChangedSince(since)
	if !ok {
		v := t.idx.Version()
		return t.ListLight(), v, true
	}
	if d.Empty() {
		return prev, d.At, false
	}
	endRead, err := t.beginTrackedRead()
	if err != nil {
		v := t.idx.Version()
		return t.ListLight(), v, true
	}
	defer endRead()
	gone := make(map[string]bool, len(d.Dropped)+len(d.Relined))
	for _, id := range d.Dropped {
		gone[id] = true
	}
	for _, id := range d.Relined {
		gone[id] = true
	}
	out := make([]TrunkInfo, 0, len(prev)+len(d.Born))
	have := make(map[string]bool, len(prev))
	for _, ti := range prev {
		if gone[ti.ID] {
			continue
		}
		have[ti.ID] = true
		out = append(out, ti)
	}
	for _, id := range slices.Concat(d.Relined, d.Born) {
		key, live := t.idx.Head(id)
		if have[id] || !live {
			continue
		}
		have[id] = true
		out = append(out, t.lightInfo(id, key))
	}
	slices.SortFunc(out, func(a, b TrunkInfo) int { return t.idx.compareTrunks(a.ID, b.ID) })
	return out, d.At, false
}

func (t *Trunks) Nodes() map[string]NodeInfo {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return nil
	}
	defer endRead()
	out := map[string]NodeInfo{}
	for key, n := range t.idx.All() {
		out[key] = *n
	}
	return out
}

func (t *Trunks) ChangedSince(since uint64) (TopologyDelta, bool) {
	return t.idx.ChangedSince(since)
}

func (t *Trunks) LightInfo(trunk TrunkID) (TrunkInfo, bool) {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return TrunkInfo{}, false
	}
	defer endRead()
	key, ok := t.idx.Head(trunk)
	if !ok {
		return TrunkInfo{}, false
	}
	return t.lightInfo(trunk, key), true
}

func (t *Trunks) Holds(trunk TrunkID) (bool, error) {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return false, err
	}
	defer endRead()
	_, ok := t.anchorOf(trunk)
	return ok, nil
}

func (t *Trunks) Kind(trunk TrunkID) (string, bool) {
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return "", false
	}
	defer endRead()
	key, ok := t.anchorOf(trunk)
	if !ok {
		return "", false
	}
	n := t.node(key)
	if n == nil {
		return "", false
	}
	return n.Kind, true
}
