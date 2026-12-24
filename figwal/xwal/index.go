package xwal

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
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

type Index struct {
	mu       sync.RWMutex
	nodes    map[string]*NodeInfo
	heads    map[string]string
	unread   map[string]error
	nodeSeq  int
	trunkSeq int
	readSeq  int
	version  atomic.Uint64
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

func (x *Index) All() map[string]*NodeInfo {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make(map[string]*NodeInfo, len(x.nodes))
	for k, v := range x.nodes {
		out[k] = v
	}
	return out
}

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

func (x *Index) Version() uint64 { return x.version.Load() }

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

func (x *Index) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.nodes)
}

func (x *Index) ParentOf(node string) string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if n := x.nodes[node]; n != nil {
		return n.From
	}
	return ""
}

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

func (x *Index) RebuildFrom(mainDir string, pending map[string]nodeMarker) error {
	x.rebuilds.Add(1)
	x.mu.Lock()
	defer x.mu.Unlock()
	next := &Index{nodes: map[string]*NodeInfo{}, heads: map[string]string{}, unread: map[string]error{}}
	if err := next.readTree(mainDir, pending, x.unread); err != nil {
		return err
	}
	for key := range next.unread {
		if known := x.nodes[key]; known != nil {
			next.keepKnown(key, known)
		}
	}
	x.nodes, x.heads, x.unread = next.nodes, next.heads, next.unread
	x.nodeSeq, x.trunkSeq, x.readSeq = next.nodeSeq, next.trunkSeq, next.nodeSeq
	x.barrierLocked(x.version.Add(1))
	return nil
}

func nameUnread(dir string, cause error) {
	slog.Error("xwal: a node's marker cannot be read: its figaro is not known, those forked from it wait, and nothing is deleted, moved or trimmed until the file is mended",
		"file", filepath.Join(dir, nodeMarkerName), "err", cause)
}

func (x *Index) keepKnown(key string, known *NodeInfo) {
	if known.Trunk != "" {
		if _, taken := x.heads[known.Trunk]; taken {
			return
		}
		x.heads[known.Trunk] = key
	}
	x.nodes[key] = known
}

func (x *Index) readTree(mainDir string, pending map[string]nodeMarker, aside map[string]error) error {
	root, _, err := readNodeMarker(mainDir)
	if err != nil {
		return err
	}
	if err := x.addMarkerLocked("", root, true); err != nil {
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
		key := keyName(e.Name())
		n, found, err := readNodeMarker(filepath.Join(mainDir, e.Name()))
		if err == nil && found {
			err = aside[key]
		}
		if _, waits := pending[key]; err != nil && !waits {
			x.unread[key] = err
			x.bumpSeqsLocked(key, "")
			continue
		}
		if !found {
			continue
		}
		if err := x.addMarkerLocked(key, n, false); err != nil {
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
	if n := numSuffix(trunkID, 't'); n+1 > x.trunkSeq {
		x.trunkSeq = n + 1
	}
}

const nodeMarkerName = ".node"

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
	return writeSyncedFile(filepath.Join(dir, nodeMarkerName), nodeMarkerBody(n))
}

func nodeMarkerBody(n nodeMarker) []byte {
	body := fmt.Appendf(nil, "from=%s\nkind=%s\ntrunk=%s\n", n.from, n.kind, n.trunk)
	for _, ch := range slices.Sorted(maps.Keys(n.bases)) {
		body = fmt.Appendf(body, "%s%s=%d\n", markerBasePrefix, ch, n.bases[ch])
	}
	return body
}

var errMarkerNotWhole = errors.New("it does not say what the node comes from")

func readNodeMarker(dir string) (n nodeMarker, found bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, nodeMarkerName))
	if errors.Is(err, fs.ErrNotExist) {
		return nodeMarker{}, false, nil
	}
	if err != nil {
		return nodeMarker{}, false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, cut := strings.Cut(strings.TrimSpace(line), "=")
		if !cut {
			continue
		}
		switch k {
		case "from":
			n.from, found = v, true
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
	if !found {
		return nodeMarker{}, false, fmt.Errorf("%s: %w", filepath.Join(dir, nodeMarkerName), errMarkerNotWhole)
	}
	return n, true, nil
}
