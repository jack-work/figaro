package xwal

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Index is the node/trunk index: the tree shape, and where each trunk's
// live head is.
type Index struct {
	mu       sync.RWMutex
	nodes    map[string]*NodeInfo
	heads    map[string]string // trunk id -> its one live leaf
	nodeSeq  int
	trunkSeq int
	version  atomic.Uint64
	// rebuilds counts full marker walks; a spawn must cause none.
	rebuilds atomic.Uint64
	mintID   func(kind string, taken func(prefix string) bool) string
	onSpawn  func(key string)
	journal  []journalEntry
	floor    uint64
}

type change byte

const (
	born change = iota
	relined
	dropped
)

type journalEntry struct {
	version uint64
	trunk   string
	change  change
}

const changeJournal = 1024

func newIndex(mintTrunkID func(kind string, taken func(prefix string) bool) string) *Index {
	return &Index{nodes: map[string]*NodeInfo{}, heads: map[string]string{}, mintID: mintTrunkID}
}

func (x *Index) Node(key string) (*NodeInfo, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	n, ok := x.nodes[key]
	return n, ok
}

func (x *Index) Head(trunk string) (string, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	k, ok := x.heads[trunk]
	return k, ok
}

// All is a point-in-time copy for the cold paths; hot paths use Node/Head.
func (x *Index) All() map[string]*NodeInfo {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make(map[string]*NodeInfo, len(x.nodes))
	for k, v := range x.nodes {
		out[k] = v
	}
	return out
}

// LiveTrunks is every trunk with a head, in stable display order: numeric for
// sequential t<N> ids so t2 precedes t10, lexical for caller-minted ids.
func (x *Index) LiveTrunks() []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var ids []string
	if x.mintID != nil {
		for id := range x.heads {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids
	}
	for i := 0; i < x.trunkSeq; i++ {
		if id := "t" + strconv.Itoa(i); x.heads[id] != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (x *Index) compareTrunks(a, b string) int {
	if x.mintID == nil {
		na, ea := strconv.Atoi(strings.TrimPrefix(a, "t"))
		nb, eb := strconv.Atoi(strings.TrimPrefix(b, "t"))
		if ea == nil && eb == nil {
			return na - nb
		}
	}
	return strings.Compare(a, b)
}

// Version increases on every change and on every rebuild: Refresh means "I
// re-read the disk" and must invalidate even when the tree came back identical.
func (x *Index) Version() uint64 { return x.version.Load() }

// SpawnFlat records a sibling node forked from parent at LT. The parent is
// not touched: no child list, no freeze, no continuation.
func (x *Index) SpawnFlat(parent, child, trunk, kind string) {
	x.mu.Lock()
	_, headMoved := x.heads[trunk]
	_, replaced := x.nodes[child]
	x.nodes[child] = &NodeInfo{Trunk: trunk, From: parent, Kind: kind}
	if trunk != "" {
		x.heads[trunk] = child
	}
	x.bumpSeqsLocked(child, trunk)
	v := x.version.Add(1)
	if replaced || (trunk != "" && headMoved) {
		x.barrierLocked(v)
	} else {
		x.journalLocked(journalEntry{version: v, trunk: trunk, change: born})
	}
	onSpawn := x.onSpawn
	x.mu.Unlock()
	if onSpawn != nil {
		onSpawn(child)
	}
}

func (x *Index) Reparent(node, under string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	n := x.nodes[node]
	if n == nil {
		x.barrierLocked(x.version.Add(1))
		return
	}
	moved := *n
	moved.From = under
	x.nodes[node] = &moved
	v := x.version.Add(1)
	x.journalAllLocked(v, relined, x.trunksUnderLocked(node))
}

func (x *Index) Drop(keys []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	gone := make(map[string]bool, len(keys))
	for _, k := range keys {
		gone[k] = x.nodes[k] != nil
	}
	whole := true
	var trunks []string
	for _, k := range keys {
		n := x.nodes[k]
		if n == nil {
			continue
		}
		if n.Trunk != "" && x.heads[n.Trunk] == k {
			delete(x.heads, n.Trunk)
			trunks = append(trunks, n.Trunk)
		}
		delete(x.nodes, k)
	}
	for _, n := range x.nodes {
		if gone[n.From] {
			whole = false
		}
	}
	v := x.version.Add(1)
	if !whole {
		x.barrierLocked(v)
		return
	}
	x.journalAllLocked(v, dropped, trunks)
}

func (x *Index) trunksUnderLocked(node string) []string {
	kids := make(map[string][]string, len(x.nodes))
	for k, n := range x.nodes {
		kids[n.From] = append(kids[n.From], k)
	}
	var out []string
	seen := map[string]bool{}
	var walk func(string)
	walk = func(k string) {
		if seen[k] {
			return
		}
		seen[k] = true
		if n := x.nodes[k]; n != nil && n.Trunk != "" {
			out = append(out, n.Trunk)
		}
		for _, c := range kids[k] {
			walk(c)
		}
	}
	walk(node)
	return out
}

func (x *Index) journalAllLocked(v uint64, c change, trunks []string) {
	if len(trunks) == 0 {
		x.journalLocked(journalEntry{version: v, change: c})
		return
	}
	for _, tr := range trunks {
		x.journalLocked(journalEntry{version: v, trunk: tr, change: c})
	}
}

func (x *Index) barrierLocked(v uint64) {
	x.journal = x.journal[:0]
	x.floor = v
}

func (x *Index) journalLocked(e journalEntry) {
	if len(x.journal) == changeJournal {
		x.floor = x.journal[0].version
		x.journal = append(x.journal[:0], x.journal[1:]...)
	}
	x.journal = append(x.journal, e)
}

type TopologyDelta struct {
	Born, Relined, Dropped []TrunkID
	At                     uint64
}

func (d TopologyDelta) Empty() bool {
	return len(d.Born) == 0 && len(d.Relined) == 0 && len(d.Dropped) == 0
}

func (x *Index) ChangedSince(since uint64) (TopologyDelta, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	d := TopologyDelta{At: x.version.Load()}
	if since < x.floor || since > d.At {
		return d, false
	}
	state := map[string]change{}
	var order []string
	for _, e := range x.journal {
		if e.version <= since || e.trunk == "" {
			continue
		}
		prev, seen := state[e.trunk]
		if !seen {
			order = append(order, e.trunk)
		}
		switch {
		case e.change == relined && seen && prev == born:
		default:
			state[e.trunk] = e.change
		}
	}
	for _, tr := range order {
		switch state[tr] {
		case born:
			d.Born = append(d.Born, tr)
		case relined:
			d.Relined = append(d.Relined, tr)
		case dropped:
			d.Dropped = append(d.Dropped, tr)
		}
	}
	return d, true
}

// ChildrenOf is every node forked from key. Derived, not stored: a flat
// fork writes only the child's own .from, so the parent has no list.
func (x *Index) ChildrenOf(key string) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var out []string
	for k, n := range x.nodes {
		if n.From == key {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ChildIndex is the whole from -> children adjacency under one lock.
func (x *Index) ChildIndex() map[string][]string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make(map[string][]string, len(x.nodes))
	for k, n := range x.nodes {
		out[n.From] = append(out[n.From], k)
	}
	for _, v := range out {
		sort.Strings(v)
	}
	return out
}

// Len is the node count, a bound for lineage climbs.
func (x *Index) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.nodes)
}

// ParentOf is the flat lineage link, for xwal.Config.ParentOf.
func (x *Index) ParentOf(node string) string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if n := x.nodes[node]; n != nil {
		return n.From
	}
	return ""
}

// MintNode and MintTrunk do not persist their counters and cannot fail.
// RebuildFrom recovers them from the n<N>/t<N> suffixes of directory names, so
// a crash between minting an id and creating its directory leaks one integer
// and self-corrects. Ids are opaque; gaps are not a defect.
func (x *Index) MintNode() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	id := "n" + strconv.Itoa(x.nodeSeq)
	x.nodeSeq++
	return id
}

func (x *Index) trunkPrefixTaken(prefix string) bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for id := range x.heads {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

func (x *Index) MintTrunk(kind string) string {
	if x.mintID != nil {
		return x.mintID(kind, x.trunkPrefixTaken)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	id := "t" + strconv.Itoa(x.trunkSeq)
	x.trunkSeq++
	return id
}

// RebuildFrom re-derives everything from the markers. The only path that walks,
// and it walks one directory: every node is depth-1.
func (x *Index) RebuildFrom(mainDir string, pending map[string]nodeMarker) error {
	x.rebuilds.Add(1)
	x.mu.Lock()
	defer x.mu.Unlock()
	defer func() { x.barrierLocked(x.version.Add(1)) }()
	x.nodes, x.heads = map[string]*NodeInfo{}, map[string]string{}
	x.nodeSeq, x.trunkSeq = 0, 0
	if err := x.addLocked(mainDir, "", true); err != nil {
		return err
	}
	ents, err := os.ReadDir(mainDir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		// The DIRECTORY name is the encoded form; the KEY is what callers
		// named. They differ only for a key holding a character a filesystem
		// reserves (see fsName).
		if err := x.addLocked(filepath.Join(mainDir, e.Name()), keyName(e.Name()), false); err != nil {
			return err
		}
	}
	for key, n := range pending {
		if _, known := x.nodes[key]; known {
			continue
		}
		if err := x.addMarkerLocked(key, n, false); err != nil {
			return err
		}
	}
	return nil
}

// addLocked records one node from its marker. Lineage is .node's from; the
// directory says nothing. A fork does not freeze its parent, so a node with
// a trunk id is that trunk's live head, forks or no forks.
func (x *Index) addLocked(dir, key string, isRoot bool) error {
	n, ok := readNodeMarker(dir)
	if !ok && !isRoot {
		return nil // an unfinished fork: the marker is the commit point
	}
	return x.addMarkerLocked(key, n, isRoot)
}

func (x *Index) addMarkerLocked(key string, n nodeMarker, isRoot bool) error {
	if isRoot {
		n.kind = "null"
	}
	x.nodes[key] = &NodeInfo{Trunk: n.trunk, IsRoot: isRoot, From: n.from, Kind: n.kind}
	x.bumpSeqsLocked(key, n.trunk)
	if n.trunk == "" {
		return nil
	}
	if previous, exists := x.heads[n.trunk]; exists {
		return fmt.Errorf("xwal: trunk %q has multiple live heads %q and %q", n.trunk, previous, key)
	}
	x.heads[n.trunk] = key
	return nil
}

func (x *Index) bumpSeqsLocked(key, trunkID string) {
	if key != "" {
		seg := key
		if i := strings.LastIndex(key, "/"); i >= 0 {
			seg = key[i+1:]
		}
		if n := numSuffix(seg, 'n'); n+1 > x.nodeSeq {
			x.nodeSeq = n + 1
		}
	}
	// Recovering the trunk counter matters as much: dropping it reissued t0
	// after a restart and every open failed with "multiple live heads".
	if n := numSuffix(trunkID, 't'); n+1 > x.trunkSeq {
		x.trunkSeq = n + 1
	}
}

// A node's identity lives in one file, .node.
const nodeMarkerName = ".node"

// Legacy names. Old-format knowledge lives in the migration (flatten.go), so
// a build either understands a store or refuses it.
const (
	legacyFromName  = ".from"
	legacyTrunkName = ".trunk"
)

type nodeMarker struct {
	from  string
	kind  string
	trunk string
	bases map[string]uint64
}

const markerBasePrefix = "base."

func writeNodeMarker(dir string, n nodeMarker) error {
	// writeSyncedFile already fsyncs the directory after its rename; a
	// second SyncDir here made every fork commit pay two.
	return writeSyncedFile(filepath.Join(dir, nodeMarkerName), nodeMarkerBody(n))
}

func nodeMarkerBody(n nodeMarker) []byte {
	body := fmt.Appendf(nil, "from=%s\nkind=%s\ntrunk=%s\n", n.from, n.kind, n.trunk)
	for _, ch := range slices.Sorted(maps.Keys(n.bases)) {
		body = fmt.Appendf(body, "%s%s=%d\n", markerBasePrefix, ch, n.bases[ch])
	}
	return body
}

// readNodeMarker returns the node's identity and whether it was found. It
// reads .node and nothing else; a store whose nodes predate it is migrated
// by Flatten before any of this runs, or refused.
func readNodeMarker(dir string) (n nodeMarker, ok bool) {
	b, err := os.ReadFile(filepath.Join(dir, nodeMarkerName))
	if err != nil {
		return nodeMarker{}, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found {
			continue
		}
		switch k {
		case "from":
			n.from = v
		case "kind":
			n.kind = v
		case "trunk":
			n.trunk = v
		default:
			ch, isBase := strings.CutPrefix(k, markerBasePrefix)
			base, err := strconv.ParseUint(v, 10, 64)
			if !isBase || ch == "" || err != nil {
				continue
			}
			if n.bases == nil {
				n.bases = map[string]uint64{}
			}
			n.bases[ch] = base
		}
	}
	return n, true
}
