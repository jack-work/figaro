package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/jack-work/figaro/api/form"
)

type PresentStore interface {
	Load() (form.Snapshot, uint64, error)
	Unsynced() bool
	Stage(PresentChange) (folds bool, err error)
	Commit(uint64) error
	Write(uint64) error
	Sync() func() error
	Synced(error)
	Reset(form.Snapshot, uint64) error
}

type PresentChange struct {
	Snapshot form.Snapshot
	Version  uint64
	Delta    form.Patch
	At       uint64
	Unsynced bool
}

func loadPresent(ps PresentStore) (form.Snapshot, uint64, error) {
	present, version, err := ps.Load()
	if err != nil || !ps.Unsynced() {
		return present, version, err
	}
	err = ps.Sync()()
	ps.Synced(err)
	if err != nil {
		return form.Snapshot{}, 0, err
	}
	return present, version, nil
}

type presentKeeper interface {
	PresentStore() PresentStore
}

const presentCompactEvery = 64

type presentFile struct {
	path     string
	durable  func() uint64
	unsynced *unsyncedMarks
	inFlight bool

	seq        uint64
	lines      int
	validLen   int64
	durableLen int64
	tailBad    bool
	newLog     bool
	flightLen  int64
	flightNew  bool

	staged  uint64
	line    []byte
	full    []byte
	fullSeq uint64
}

type presentRecord struct {
	Seq     uint64          `json:"seq,omitempty"`
	Version uint64          `json:"version"`
	Present json.RawMessage `json:"present"`
}

type presentLine struct {
	Seq     uint64     `json:"seq"`
	Version uint64     `json:"v"`
	At      uint64     `json:"at"`
	Patch   form.Patch `json:"patch"`
}

func (p *presentFile) tmp() string { return p.path + ".tmp" }

func (p *presentFile) logPath() string { return strings.TrimSuffix(p.path, ".json") + ".log" }

func (p *presentFile) Load() (form.Snapshot, uint64, error) {
	snap, version, err := p.loadSnapshot()
	if err != nil {
		return form.Snapshot{}, 0, err
	}
	raw, err := os.ReadFile(p.logPath())
	if errors.Is(err, os.ErrNotExist) {
		return snap, version, nil
	}
	if err != nil {
		return form.Snapshot{}, 0, err
	}
	if p.unsynced != nil {
		p.inFlight = p.unsynced.on(p.path)
		p.newLog = p.inFlight
	}
	durable := uint64(0)
	knowDurable := false
	r := bufio.NewReader(bytes.NewReader(raw))
	var at int64
	for {
		text, rerr := r.ReadBytes('\n')
		if rerr != nil {
			p.tailBad = len(text) > 0
			break
		}
		line, ok := decodePresentLine(text)
		if !ok {
			p.tailBad = true
			break
		}
		if line.Seq <= p.seq {
			at += int64(len(text))
			continue
		}
		if p.durable != nil {
			if !knowDurable {
				durable, knowDurable = p.durable(), true
			}
			if line.At > durable {
				p.tailBad = true
				break
			}
		}
		snap = snap.Apply(line.Patch)
		version, p.seq = line.Version, line.Seq
		p.lines++
		at += int64(len(text))
	}
	p.validLen, p.durableLen = at, at
	return snap, version, nil
}

type unsyncedMarks struct {
	at atomic.Pointer[map[string]*presentFile]
}

func (m *unsyncedMarks) all() map[string]*presentFile {
	if at := m.at.Load(); at != nil {
		return *at
	}
	return nil
}

func (m *unsyncedMarks) on(path string) bool { return m.all()[path] != nil }

func (m *unsyncedMarks) set(path string, writer *presentFile) {
	m.change(func(now map[string]*presentFile) bool { return now[path] != writer }, func(next map[string]*presentFile) { next[path] = writer })
}

func (m *unsyncedMarks) clear(path string, writer *presentFile) {
	m.change(func(now map[string]*presentFile) bool { return now[path] == writer && writer != nil }, func(next map[string]*presentFile) { delete(next, path) })
}

func (m *unsyncedMarks) forget(path string) {
	m.change(func(now map[string]*presentFile) bool { return now[path] != nil }, func(next map[string]*presentFile) { delete(next, path) })
}

func (m *unsyncedMarks) change(needed func(map[string]*presentFile) bool, edit func(map[string]*presentFile)) {
	for {
		old := m.at.Load()
		now := map[string]*presentFile{}
		if old != nil {
			now = *old
		}
		if !needed(now) {
			return
		}
		next := make(map[string]*presentFile, len(now)+1)
		maps.Copy(next, now)
		edit(next)
		if m.at.CompareAndSwap(old, &next) {
			return
		}
	}
}

func (p *presentFile) Unsynced() bool { return p.inFlight }

func (p *presentFile) markUnsynced() {
	if p.unsynced != nil {
		p.unsynced.set(p.path, p)
	}
}

func (p *presentFile) markSynced() {
	p.inFlight = false
	if p.unsynced != nil {
		p.unsynced.clear(p.path, p)
	}
}

func (p *presentFile) loadSnapshot() (form.Snapshot, uint64, error) {
	raw, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return form.Snapshot{}, 0, nil
	}
	if err != nil {
		return form.Snapshot{}, 0, err
	}
	var rec presentRecord
	var snap form.Snapshot
	err = json.Unmarshal(raw, &rec)
	if err == nil && len(rec.Present) > 0 {
		err = json.Unmarshal(rec.Present, &snap)
	}
	if err != nil {
		slog.Warn("form present state unreadable: kept as unreadable until rebuilt", "path", p.path, "err", err)
		why, _ := json.Marshal(err.Error())
		return form.Snapshot{}.SetPath(presentUnreadableKey, why), 0, nil
	}
	p.seq = rec.Seq
	return snap, rec.Version, nil
}

func decodePresentLine(text []byte) (presentLine, bool) {
	sum, body, ok := bytes.Cut(bytes.TrimSuffix(text, []byte("\n")), []byte(" "))
	if !ok {
		return presentLine{}, false
	}
	want, err := strconv.ParseUint(string(sum), 16, 32)
	if err != nil || uint32(want) != crc32.ChecksumIEEE(body) {
		return presentLine{}, false
	}
	var line presentLine
	if json.Unmarshal(body, &line) != nil {
		return presentLine{}, false
	}
	return line, true
}

func (p *presentFile) Stage(c PresentChange) (bool, error) {
	p.staged, p.line, p.full = 0, nil, nil
	if c.Delta.IsIdentity() || (!c.Unsynced && p.lines+1 >= presentCompactEvery) {
		full, err := p.snapshotBytes(c.Snapshot, c.Version, p.seq+1)
		if err != nil {
			return false, err
		}
		p.full, p.fullSeq = full, p.seq+1
	} else {
		body, err := json.Marshal(presentLine{Seq: p.seq + 1, Version: c.Version, At: c.At, Patch: c.Delta})
		if err != nil {
			return false, err
		}
		p.line = fmt.Appendf(nil, "%08x %s\n", crc32.ChecksumIEEE(body), body)
	}
	p.staged = c.Version
	return p.full != nil, nil
}

func (p *presentFile) snapshotBytes(snap form.Snapshot, version, seq uint64) ([]byte, error) {
	present, err := snap.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return json.Marshal(presentRecord{Seq: seq, Version: version, Present: present})
}

func (p *presentFile) takeStaged(version uint64) (full, line []byte, seq uint64, err error) {
	if p.staged != version {
		return nil, nil, 0, fmt.Errorf("%s: version %d committed, %d staged", p.path, version, p.staged)
	}
	full, line, seq = p.full, p.line, p.fullSeq
	p.staged, p.full, p.line = 0, nil, nil
	return full, line, seq, nil
}

func (p *presentFile) Commit(version uint64) error {
	full, line, seq, err := p.takeStaged(version)
	if err != nil {
		return err
	}
	if full != nil {
		return p.writeSnapshot(full, seq)
	}
	if err := p.appendLine(line); err != nil {
		return err
	}
	err = p.Sync()()
	p.Synced(err)
	return err
}

func (p *presentFile) Write(version uint64) error {
	full, line, _, err := p.takeStaged(version)
	if err != nil {
		return err
	}
	if full != nil {
		return fmt.Errorf("%s: version %d folds the log, and only Commit writes a fold", p.path, version)
	}
	return p.appendLine(line)
}

func (p *presentFile) Sync() func() error {
	path, dir, newLog := p.logPath(), filepath.Dir(p.path), p.newLog
	p.flightLen, p.flightNew, p.newLog = p.validLen, newLog, false
	return func() error {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		err = f.Sync()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil && newLog {
			err = syncDir(dir)
		}
		return err
	}
}

func (p *presentFile) Synced(err error) {
	if err == nil {
		p.durableLen = p.flightLen
		if p.validLen == p.flightLen {
			p.markSynced()
		}
		return
	}
	p.tailBad, p.validLen, p.newLog = true, p.durableLen, p.newLog || p.flightNew
}

func (p *presentFile) Reset(snap form.Snapshot, version uint64) error {
	full, err := p.snapshotBytes(snap, version, p.seq+1)
	if err != nil {
		return err
	}
	return p.writeSnapshot(full, p.seq+1)
}

func (p *presentFile) writeSnapshot(body []byte, seq uint64) error {
	dir := filepath.Dir(p.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p.tmp(), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(p.tmp(), p.path); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	p.seq, p.lines = seq, 0
	if err := truncateSynced(p.logPath(), 0); err != nil {
		p.tailBad = true
		return err
	}
	p.validLen, p.durableLen, p.tailBad, p.newLog = 0, 0, false, false
	p.markSynced()
	return nil
}

func (p *presentFile) appendLine(line []byte) error {
	if p.tailBad {
		if err := truncateSynced(p.logPath(), p.validLen); err != nil {
			return err
		}
		p.tailBad = false
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		return err
	}
	_, statErr := os.Stat(p.logPath())
	f, err := os.OpenFile(p.logPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) {
		p.newLog = true
	}
	p.markUnsynced()
	_, werr := f.Write(line)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		p.tailBad = true
		return werr
	}
	p.seq++
	p.lines++
	p.validLen += int64(len(line))
	return nil
}

func truncateSynced(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		return err
	}
	return f.Sync()
}

func (b *XwalBackend) presentPath(id string) string {
	return filepath.Join(studyIndexRoot(b.root), strings.TrimPrefix(id, "@")+".json")
}

func (s *XwalStore) presentFile(id string) *presentFile {
	return &presentFile{path: filepath.Join(studyIndexRoot(s.root), strings.TrimPrefix(id, "@")+".json"), unsynced: &s.unsyncedPresent}
}

func (l *compactingStumpLog) PresentStore() PresentStore { return l.store.presentFile(l.stump) }

func (l *xwalFormLog) PresentStore() PresentStore {
	p := l.backend.store.presentFile(l.ariaID)
	p.durable = l.durableIndex
	return l.backend.wrappedPresent(p)
}

func (b *XwalBackend) wrappedPresent(p *presentFile) PresentStore {
	if b.wrapPresent != nil {
		return b.wrapPresent(p)
	}
	return p
}

func (l *xwalFormLog) durableIndex() uint64 {
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return 0
	}
	defer xw.Close()
	_, last, _ := xw.ChannelBounds(chanForm)
	return last
}
