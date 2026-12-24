package xwal

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
)

var ErrUnreadMarker = errors.New("a node's marker cannot be read, so nobody knows whose history it shares")

func (t *Trunks) EveryMarkerRead(touched ...string) error {
	t.readUnreadAgain()
	key, cause := t.idx.firstUnread()
	if key == "" || t.idx.allBornSinceTheReading(touched) {
		return nil
	}
	return t.unreadError(key, cause)
}

func (t *Trunks) readUnreadAgain() {
	for _, key := range t.idx.unreadKeys() {
		t.readMarkerAgain(key)
	}
}

func (t *Trunks) Known(key string) error {
	if t.idx.whyUnknown(key) == nil {
		return nil
	}
	t.readMarkerAgain(key)
	if cause := t.idx.whyUnknown(key); cause != nil {
		return t.unreadError(key, cause)
	}
	return nil
}

func (t *Trunks) unreadError(key string, cause error) error {
	return fmt.Errorf("xwal: %w: mend the file %s: %w", ErrUnreadMarker, filepath.Join(t.irDir(key), nodeMarkerName), cause)
}

func (t *Trunks) readMarkerAgain(key string) {
	n, found, err := readNodeMarker(t.irDir(key))
	made := err != nil && namesAStump(key)
	if made {
		n, err = t.makeStumpMarkerAnew(key, err)
		found = err == nil
	}
	if err == nil && found && !made && t.unclean {
		_, err = t.repairForkMarkersOf(key, n)
	}
	joined, err := t.idx.readAgain(key, n, found, err)
	if err != nil || !joined {
		return
	}
	if !made {
		slog.Info("xwal: a node's marker can be read again", "dir", t.irDir(key), "trunk", n.trunk)
	}
	if t.onMarkerRead != nil && n.trunk != "" {
		t.onMarkerRead(n.trunk)
	}
}

func namesAStump(key string) bool { return numSuffix(key, 'n') < 0 }

func (t *Trunks) makeStumpMarkerAnew(name string, cause error) (nodeMarker, error) {
	write := t.cfg.mayWrite && errors.Is(cause, errMarkerNotWhole)
	bases, err := t.basesOfStump(name, write)
	if err != nil {
		return nodeMarker{}, fmt.Errorf("%w; it cannot be made anew: %w", cause, err)
	}
	n := nodeMarker{kind: "loadout", bases: bases}
	if write {
		if err := writeNodeMarker(t.irDir(name), n); err != nil {
			return nodeMarker{}, fmt.Errorf("%w; it cannot be made anew: %w", cause, err)
		}
	}
	if t.node(name) == nil {
		slog.Warn("xwal: the marker of a stump could not be read whole; what it says is known from its fork markers",
			"file", filepath.Join(t.irDir(name), nodeMarkerName), "bases", bases, "written_anew", write, "err", cause)
	}
	return n, nil
}

func (t *Trunks) basesOfStump(name string, write bool) (map[string]uint64, error) {
	channels, err := channelNames(t.root)
	if err != nil {
		return nil, err
	}
	bases := map[string]uint64{}
	var torn []string
	for _, ch := range channels {
		gone, err := absent(t.channelDir(ch, name))
		if err != nil {
			return nil, err
		}
		if gone {
			continue
		}
		base, err := readForkBaseFile(t.channelDir(ch, name))
		var unreadable *fs.PathError
		switch {
		case errors.As(err, &unreadable) && !errors.Is(err, fs.ErrNotExist):
			return nil, err
		case err != nil:
			torn = append(torn, ch)
		case ch == t.main || base > 1:
			bases[ch] = base
		}
	}
	if len(torn) == 0 {
		return bases, nil
	}
	atBirth, err := t.channelBases("", 0)
	if err != nil {
		return nil, err
	}
	codec, err := t.codec()
	if err != nil {
		return nil, err
	}
	for _, ch := range torn {
		own, err := segmentBases(t.channelDir(ch, name), codec)
		if err != nil {
			return nil, err
		}
		base := max(atBirth[ch].base, 1)
		if len(own) > 0 {
			base = own[0]
		}
		if write {
			if err := writeForkMarker(t.channelDir(ch, name), base); err != nil {
				return nil, err
			}
		}
		if ch == t.main || base > 1 {
			bases[ch] = base
		}
	}
	return bases, nil
}

func (t *Trunks) OnMarkerRead(hear func(trunk TrunkID)) { t.onMarkerRead = hear }

func (t *Trunks) Vanished(trunk TrunkID) (bool, error) {
	if err := t.ensureCurrentTopology(); err != nil {
		return false, err
	}
	if t.hasHead(trunk) {
		return false, nil
	}
	if err := t.EveryMarkerRead(); err != nil {
		return false, err
	}
	return !t.hasHead(trunk), nil
}

func (x *Index) readAgain(key string, n nodeMarker, found bool, cause error) (joined bool, err error) {
	x.mu.Lock()
	if _, unread := x.unread[key]; !unread {
		x.mu.Unlock()
		return false, nil
	}
	if other, taken := x.heads[n.trunk]; cause == nil && found && taken && other != key {
		cause = fmt.Errorf("its trunk %q already has the head %q", n.trunk, other)
	}
	if cause != nil {
		x.unread[key] = cause
		x.mu.Unlock()
		return false, cause
	}
	delete(x.unread, key)
	x.forgetNodeLocked(key)
	v := x.version.Add(1)
	x.barrierLocked(v)
	if !found {
		x.mu.Unlock()
		return false, nil
	}
	x.nodes[key] = &NodeInfo{Trunk: n.trunk, From: n.from, Kind: n.kind}
	if n.trunk != "" {
		x.heads[n.trunk] = key
	}
	x.bumpSeqsLocked(key, n.trunk)
	onSpawn := x.onSpawn
	x.mu.Unlock()
	if onSpawn != nil {
		onSpawn(key)
	}
	return true, nil
}

func (x *Index) setUnread(key string, cause error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.forgetNodeLocked(key)
	if x.unread == nil {
		x.unread = map[string]error{}
	}
	x.unread[key] = cause
	x.barrierLocked(x.version.Add(1))
}

func (x *Index) forgetNodeLocked(key string) {
	if n := x.nodes[key]; n != nil && x.heads[n.Trunk] == key {
		delete(x.heads, n.Trunk)
	}
	delete(x.nodes, key)
}

func (x *Index) allUnread() map[string]error {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return maps.Clone(x.unread)
}

func (x *Index) unreadKeys() []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return slices.Sorted(maps.Keys(x.unread))
}

func (x *Index) firstUnread() (key string, cause error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for k, c := range x.unread {
		if key == "" || k < key {
			key, cause = k, c
		}
	}
	return key, cause
}

func (x *Index) whyUnknown(key string) error {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if x.nodes[key] != nil {
		return nil
	}
	return x.unread[key]
}

func (x *Index) allBornSinceTheReading(keys []string) bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, key := range keys {
		if numSuffix(key, 'n') < x.readSeq {
			return false
		}
	}
	return len(keys) > 0
}
