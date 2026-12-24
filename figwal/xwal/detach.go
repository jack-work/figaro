package xwal

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/jack-work/figaro/figwal/disk"
	"github.com/jack-work/figaro/figwal/log"
	"github.com/jack-work/figaro/figwal/segment"
)

var ErrAbsorbConflict = errors.New("xwal: a segment below the fork base is not the parent's prefix")

func (t *Trunks) Detach(node string) error {
	if node == "" {
		return fmt.Errorf("xwal: cannot detach the root")
	}
	if t.sealed.Load() {
		return ErrClosed
	}
	if err := t.EveryMarkerRead(node); err != nil {
		return err
	}
	from, err := t.absorbForDetach(node)
	if err != nil {
		return err
	}
	t.detachStep("absorbed")
	return t.publishDetach(node, from)
}

func (t *Trunks) absorbForDetach(node string) (string, error) {
	t.cutMu.RLock()
	defer t.cutMu.RUnlock()
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return "", err
	}
	defer endRead()
	unlockNode := lockAbsorb("detach\x00" + canonicalDir(t.irDir(node)))
	defer unlockNode()
	n := t.node(node)
	if n == nil {
		return "", fmt.Errorf("%w %q", ErrUnknownTrunk, node)
	}

	x, err := t.openHotTopology(node)
	if err != nil {
		return "", err
	}
	defer x.Close()
	type pending struct {
		channel, dir string
		log          *log.Log
		base         uint64
		initial      []byte
	}
	var dirs []string
	var absorb []pending
	for _, c := range x.Channels() {
		ch := x.channel(c.Name)
		dir := filepath.Join(t.root, c.Name, fsName(node))
		if _, serr := os.Stat(dir); os.IsNotExist(serr) {
			continue
		} else if serr != nil {
			return "", serr
		}
		dirs = append(dirs, dir)
		chLog, lerr := ch.Log()
		if lerr != nil {
			return "", fmt.Errorf("xwal: detach %q channel %q: %w", node, c.Name, lerr)
		}
		base := chLog.ForkBase()
		if base <= 1 {
			continue
		}
		absorb = append(absorb, pending{c.Name, dir, chLog, base, ch.absorbInitial()})
	}
	keys := make([]string, 0, len(absorb))
	for _, p := range absorb {
		keys = append(keys, canonicalDir(p.dir))
	}
	slices.Sort(keys)
	for _, k := range keys {
		defer lockAbsorb(k)()
	}
	for _, p := range absorb {
		if err := absorbPrefix(p.dir, p.log, p.base, p.initial, x.codec); err != nil {
			return "", fmt.Errorf("xwal: detach %q channel %q: %w", node, p.channel, err)
		}
	}

	for _, dir := range dirs {
		if err := writeForkMarker(dir, 1); err != nil {
			return "", err
		}
	}
	kind := "conversation"
	if n.Kind != "" {
		kind = n.Kind
	}
	if err := t.syncForkCaches(node); err != nil {
		return "", err
	}
	if err := writeNodeMarker(t.irDir(node), nodeMarker{kind: kind, trunk: n.Trunk}); err != nil {
		return "", err
	}
	t.detachStep("absorbing")
	return n.From, nil
}

func (t *Trunks) publishDetach(node, from string) error {
	endMutation, err := t.beginFlatCreate()
	if err != nil {
		return err
	}
	defer endMutation()
	n := t.node(node)
	if n == nil {
		return fmt.Errorf("%w %q", ErrUnknownTrunk, node)
	}
	if n.From != from {
		return nil
	}
	return t.reshape(func() error { t.idx.Reparent(node, ""); return nil })
}

var absorbLocks = struct {
	sync.Mutex
	held map[string]*keyedLock
}{held: map[string]*keyedLock{}}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

func lockAbsorb(key string) func() {
	absorbLocks.Lock()
	l := absorbLocks.held[key]
	if l == nil {
		l = &keyedLock{}
		absorbLocks.held[key] = l
	}
	l.refs++
	absorbLocks.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		absorbLocks.Lock()
		if l.refs--; l.refs == 0 {
			delete(absorbLocks.held, key)
		}
		absorbLocks.Unlock()
	}
}

func canonicalDir(dir string) string {
	if p, err := filepath.EvalSymlinks(dir); err == nil {
		return p
	}
	if p, err := filepath.Abs(dir); err == nil {
		return p
	}
	return filepath.Clean(dir)
}

func absorbPrefix(dir string, src *log.Log, base uint64, initial []byte, codec segment.SegmentCodec) error {
	if base <= 1 {
		return nil
	}
	tmpName, from, err := buildAbsorbed(dir, src, base, initial, codec)
	if err != nil {
		return err
	}
	defer os.Remove(tmpName)
	if from > 1 {
		if err := disk.StubHole(dir, segFileName(1, codec)); err != nil {
			return err
		}
	}
	name := segFileName(from, codec)
	if err := os.Link(tmpName, filepath.Join(dir, name)); errors.Is(err, fs.ErrExist) {
		same, cerr := sameFileBytes(tmpName, filepath.Join(dir, name))
		if cerr != nil {
			return cerr
		}
		if !same {
			return fmt.Errorf("%w: %s base %d segment %s", ErrAbsorbConflict, dir, base, name)
		}
	} else if err != nil {
		return err
	}
	return disk.SyncDir(dir)
}

func buildAbsorbed(dir string, src *log.Log, base uint64, initial []byte, codec segment.SegmentCodec) (path string, from uint64, err error) {
	from, header := uint64(1), initial
	if initial != nil && src.Floor() > 0 {
		h, segBase, err := src.SegmentHeaderAt(base - 1)
		if err != nil {
			return "", 0, err
		}
		from, header = segBase, h
	}
	f, err := os.CreateTemp(dir, ".absorb-*")
	if err != nil {
		return "", 0, err
	}
	path = f.Name()
	defer func() {
		if err != nil {
			os.Remove(path)
			path = ""
		}
	}()
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	seg, err := segment.Open(path, codec, from, 0)
	if err != nil {
		return "", 0, err
	}
	if header != nil {
		if err := seg.WriteHeader(header); err != nil {
			seg.Close()
			return "", 0, err
		}
	}
	if err := copyBelow(seg, src, from, base); err != nil {
		seg.Close()
		return "", 0, err
	}
	if err := seg.Sync(); err != nil {
		seg.Close()
		return "", 0, err
	}
	if err := seg.Close(); err != nil {
		return "", 0, err
	}
	return path, from, nil
}

func copyBelow(seg *segment.Segment, src *log.Log, from, base uint64) error {
	for idx := from; idx < base; {
		first, last, payload, err := src.RunAt(idx)
		if err != nil {
			return err
		}
		if first != idx || last >= base {
			return fmt.Errorf("%w: [%d, %d] is cut by a copy of [%d, %d]", disk.ErrCompacted, first, last, from, base-1)
		}
		if _, err := seg.AppendRun(last-first+1, payload); err != nil {
			return err
		}
		idx = last + 1
	}
	return nil
}

func finishInterruptedAbsorb(dir string, l *log.Log, initial []byte, codec segment.SegmentCodec) error {
	base := l.ForkBase()
	if base <= 1 {
		return nil
	}
	if segs := l.SegmentBaseIndexes(); len(segs) == 0 || segs[0] >= base {
		return nil
	}
	unlock := lockAbsorb(canonicalDir(dir))
	defer unlock()
	onDisk, err := readForkBaseFile(dir)
	if err != nil {
		return err
	}
	if onDisk <= 1 {
		l.AdoptAbsorbedPrefix()
		return nil
	}
	if onDisk != base {
		return fmt.Errorf("%w: %s .fork says base %d, the open log %d", ErrAbsorbConflict, dir, onDisk, base)
	}
	own, err := segmentBases(dir, codec)
	if err != nil {
		return err
	}
	if len(own) == 0 {
		return fmt.Errorf("%w: %s base %d: only a hole below the base", ErrAbsorbConflict, dir, base)
	}
	first := own[0]
	tmp, from, err := buildAbsorbed(dir, l, base, initial, codec)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	name := segFileName(first, codec)
	if first != from {
		return fmt.Errorf("%w: %s base %d segment %s, absorb starts at %d", ErrAbsorbConflict, dir, base, name, from)
	}
	ok, err := fileHasPrefix(filepath.Join(dir, name), tmp)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s base %d segment %s", ErrAbsorbConflict, dir, base, name)
	}
	if err := writeForkMarker(dir, 1); err != nil {
		return err
	}
	l.AdoptAbsorbedPrefix()
	return nil
}

func sameFileBytes(a, b string) (bool, error) {
	x, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	y, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(x, y), nil
}

func fileHasPrefix(path, prefixPath string) (bool, error) {
	want, err := os.ReadFile(prefixPath)
	if err != nil {
		return false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	got := make([]byte, len(want))
	n, err := f.ReadAt(got, 0)
	if n < len(want) {
		if err == nil || errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, err
	}
	return bytes.Equal(got, want), nil
}
