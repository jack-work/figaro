package xwal

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	schedNotes = "notes"
	schedTape  = "tape"
)

type schedNote struct {
	mainLT  uint64
	payload []byte
}

type schedTrunk struct {
	id       string
	from     string
	tailFork bool
	main     []string
	cursors  []int
	notes    []schedNote
	tape     []string
	removed  bool
}

type schedModel struct {
	t      *testing.T
	dir    string
	s      *Store
	trunks []*schedTrunk
	byID   map[string]*schedTrunk
	ops    []string
	n      int
}

func schedOptions() StoreOptions {
	return StoreOptions{
		Main: "main", SegmentSize: 512, IdleUnload: -1,
		Opaque: []string{schedNotes}, Unkeyed: []string{schedTape},
	}
}

func (m *schedModel) logf(format string, args ...any) {
	m.ops = append(m.ops, fmt.Sprintf(format, args...))
}

func (m *schedModel) failf(format string, args ...any) {
	m.t.Helper()
	m.t.Fatalf("%s\nschedule:\n  %s", fmt.Sprintf(format, args...), strings.Join(m.ops, "\n  "))
}

func (m *schedModel) live() []*schedTrunk {
	var out []*schedTrunk
	for _, tr := range m.trunks {
		if !tr.removed {
			out = append(out, tr)
		}
	}
	return out
}

func (m *schedModel) pick(b byte) *schedTrunk {
	if len(m.trunks) == 0 {
		return nil
	}
	if b&0x80 != 0 {
		return m.trunks[int(b&0x7f)%len(m.trunks)]
	}
	l := m.live()
	if len(l) == 0 {
		return nil
	}
	return l[int(b)%len(l)]
}

func (m *schedModel) unknown(tr *schedTrunk, err error) bool {
	if !tr.removed {
		return false
	}
	if err == nil {
		m.failf("an operation on removed %s succeeded", tr.id)
	}
	return true
}

func (m *schedModel) spawn() {
	id, err := m.s.Trunks.SpawnUnderRoot()
	if err != nil {
		m.failf("spawn: %v", err)
	}
	m.logf("spawn -> %s", id)
	rs, err := m.s.RecordsFrom(id, "main", 0, 0)
	if err != nil {
		m.failf("read new %s: %v", id, err)
	}
	tr := &schedTrunk{id: id}
	for _, r := range rs {
		tr.main = append(tr.main, string(r.Payload))
		tr.cursors = append(tr.cursors, 0)
	}
	m.add(tr)
}

func (m *schedModel) add(tr *schedTrunk) {
	if m.byID[tr.id] != nil {
		m.failf("trunk id %s minted twice", tr.id)
	}
	m.byID[tr.id] = tr
	m.trunks = append(m.trunks, tr)
}

func (m *schedModel) appendMain(tr *schedTrunk) {
	m.n++
	p := fmt.Sprintf(`"%s:m%d"`, tr.id, m.n)
	m.logf("append main %s %s", tr.id, p)
	lt, err := m.s.Append(tr.id, "main", 0, []byte(p), nil)
	if m.unknown(tr, err) {
		return
	}
	if err != nil {
		m.failf("append main %s: %v", tr.id, err)
	}
	if want := uint64(len(tr.main) + 1); lt != want {
		m.failf("append main %s: lt %d, want %d", tr.id, lt, want)
	}
	tr.main = append(tr.main, p)
	tr.cursors = append(tr.cursors, len(tr.tape))
}

func (m *schedModel) appendNote(tr *schedTrunk, arg byte) {
	m.n++
	p := fmt.Appendf(nil, "%s:n%d", tr.id, m.n)
	p = append(p, bytes.Repeat([]byte{arg}, int(arg%7))...)
	m.logf("append notes %s %q", tr.id, p)
	lt, err := m.s.Append(tr.id, schedNotes, 0, p, nil)
	if m.unknown(tr, err) {
		return
	}
	if err != nil {
		m.failf("append notes %s: %v", tr.id, err)
	}
	if want := uint64(len(tr.notes) + 1); lt != want {
		m.failf("append notes %s: lt %d, want %d", tr.id, lt, want)
	}
	tr.notes = append(tr.notes, schedNote{mainLT: uint64(len(tr.main) + 1), payload: p})
}

func (m *schedModel) appendTape(tr *schedTrunk) {
	m.n++
	p := fmt.Sprintf(`{"t":"%s:t%d"}`, tr.id, m.n)
	m.logf("append tape %s %s", tr.id, p)
	lt, err := m.s.Append(tr.id, schedTape, 0, []byte(p), nil)
	if m.unknown(tr, err) {
		return
	}
	if err != nil {
		m.failf("append tape %s: %v", tr.id, err)
	}
	if want := uint64(len(tr.tape) + 1); lt != want {
		m.failf("append tape %s: lt %d, want %d", tr.id, lt, want)
	}
	tr.tape = append(tr.tape, p)
}

func (m *schedModel) fork(tr *schedTrunk, arg byte) {
	at := uint64(int(arg) % (len(tr.main) + 2))
	m.logf("fork %s at %d", tr.id, at)
	if !tr.removed {
		m.settle(tr)
	}
	id, err := m.s.Fork(tr.id, at)
	if m.unknown(tr, err) {
		return
	}
	if err != nil {
		m.failf("fork %s at %d: %v", tr.id, at, err)
	}
	m.logf("  -> %s", id)
	child := &schedTrunk{id: id, from: tr.id}
	tail := at == 0 || at >= uint64(len(tr.main))
	child.tailFork = tail
	keep := len(tr.main)
	if !tail {
		keep = int(at)
	}
	child.main = slices.Clone(tr.main[:keep])
	child.cursors = slices.Clone(tr.cursors[:keep])
	for _, n := range tr.notes {
		if n.mainLT <= uint64(keep) {
			child.notes = append(child.notes, n)
		}
	}
	tapeKeep := len(tr.tape)
	if !tail {
		tapeKeep = min(tr.cursors[keep-1], len(tr.tape))
	}
	child.tape = slices.Clone(tr.tape[:tapeKeep])
	m.add(child)
}

func (m *schedModel) cut(tr *schedTrunk, arg byte) {
	ch := schedNotes
	n := len(tr.notes)
	if arg&1 == 1 {
		ch, n = schedTape, len(tr.tape)
	}
	from := uint64(int(arg>>1)%(n+2) + 1)
	m.logf("cut %s %s from %d", tr.id, ch, from)
	err := m.s.TruncateFrom(tr.id, ch, from)
	if m.unknown(tr, err) {
		return
	}
	if err != nil {
		m.failf("cut %s %s from %d: %v", tr.id, ch, from, err)
	}
	keep := min(int(from-1), n)
	if ch == schedNotes {
		tr.notes = tr.notes[:keep]
	} else {
		tr.tape = tr.tape[:keep]
	}
}

func (m *schedModel) descends(tr, from *schedTrunk) bool {
	for a := tr; a != nil; a = m.byID[a.from] {
		if a == from {
			return true
		}
	}
	return false
}

func (m *schedModel) mustFollow(tr, from *schedTrunk) bool {
	for a := tr; a != nil && a != from; a = m.byID[a.from] {
		if !a.tailFork {
			return false
		}
	}
	return m.descends(tr, from)
}

func (m *schedModel) remove(tr *schedTrunk, recursive bool) {
	m.logf("remove %s recursive=%v", tr.id, recursive)
	err := m.s.Remove(tr.id, recursive)
	if m.unknown(tr, err) {
		return
	}
	if err != nil {
		if !recursive {
			return
		}
		m.failf("remove %s: %v", tr.id, err)
	}
	for _, o := range m.live() {
		_, isLive := m.s.HeadNode(o.id)
		switch {
		case o == tr && isLive:
			m.failf("removed %s is still live", tr.id)
		case !isLive && !m.descends(o, tr):
			m.failf("removing %s took %s, not its descendant", tr.id, o.id)
		case isLive && recursive && m.mustFollow(o, tr):
			m.failf("removing %s recursively left %s, tail-forked from it", tr.id, o.id)
		case isLive && !recursive && o != tr && m.mustFollow(o, tr):
			m.failf("removing %s alone succeeded with %s still forked from it", tr.id, o.id)
		}
		if !isLive {
			o.removed = true
		}
	}
}

func (m *schedModel) reopen() {
	m.logf("reopen")
	if err := m.s.Close(); err != nil {
		m.failf("close: %v", err)
	}
	s, err := OpenStore(m.dir, schedOptions())
	if err != nil {
		m.failf("reopen: %v", err)
	}
	m.s = s
}

func (m *schedModel) readChannel(id, ch string) []Record {
	infos, err := m.s.Channels(id)
	if err != nil {
		m.failf("channels %s: %v", id, err)
	}
	var last uint64
	for _, c := range infos {
		if c.Name == ch {
			if c.Err != nil {
				m.failf("%s %s: %v", id, ch, c.Err)
			}
			if !c.Absent {
				last = c.Last
			}
		}
	}
	var out []Record
	for lt := uint64(1); lt <= last; lt++ {
		r, err := m.s.ReadAt(id, ch, lt)
		if err != nil {
			m.failf("read %s %s %d of %d: %v", id, ch, lt, last, err)
		}
		out = append(out, r)
	}
	return out
}

func (m *schedModel) verify(phase string) {
	m.t.Helper()
	for _, tr := range m.trunks {
		_, isLive := m.s.HeadNode(tr.id)
		if tr.removed {
			if isLive {
				m.failf("%s: removed %s is live", phase, tr.id)
			}
			continue
		}
		if !isLive {
			m.failf("%s: %s vanished", phase, tr.id)
		}
		rs, err := m.s.RecordsFrom(tr.id, "main", 0, 0)
		if err != nil {
			m.failf("%s: read main %s: %v", phase, tr.id, err)
		}
		var got []string
		for _, r := range rs {
			got = append(got, string(r.Payload))
		}
		if !slices.Equal(got, tr.main) {
			m.failf("%s: %s main\n got %q\nwant %q", phase, tr.id, got, tr.main)
		}
		notes := m.readChannel(tr.id, schedNotes)
		if len(notes) != len(tr.notes) {
			m.failf("%s: %s notes: %d records, want %d", phase, tr.id, len(notes), len(tr.notes))
		}
		for i, r := range notes {
			w := tr.notes[i]
			if !bytes.Equal(r.Payload, w.payload) || r.MainLT != w.mainLT {
				m.failf("%s: %s notes %d: got (%d,%q), want (%d,%q)", phase, tr.id, i+1, r.MainLT, r.Payload, w.mainLT, w.payload)
			}
		}
		tape := m.readChannel(tr.id, schedTape)
		var gotTape []string
		for _, r := range tape {
			gotTape = append(gotTape, string(r.Payload))
		}
		if !slices.Equal(gotTape, tr.tape) && !(len(gotTape) == 0 && len(tr.tape) == 0) {
			m.failf("%s: %s tape\n got %q\nwant %q", phase, tr.id, gotTape, tr.tape)
		}
	}
}

func newSchedModel(t *testing.T) *schedModel {
	dir := t.TempDir()
	s, err := OpenStore(dir, schedOptions())
	if err != nil {
		t.Fatal(err)
	}
	m := &schedModel{t: t, dir: dir, s: s, byID: map[string]*schedTrunk{}}
	t.Cleanup(func() { m.s.Close() })
	m.spawn()
	return m
}

func (m *schedModel) step(op, arg byte) {
	tr := m.pick(arg)
	switch op % 16 {
	case 0:
		m.spawn()
	case 1, 2, 3:
		if tr != nil {
			m.appendMain(tr)
		}
	case 4, 5:
		if tr != nil {
			m.appendNote(tr, arg)
		}
	case 6:
		if tr != nil {
			m.appendTape(tr)
		}
	case 7, 8:
		if tr != nil {
			m.fork(tr, op>>4)
		}
	case 9, 10:
		if tr != nil {
			m.cut(tr, op>>4)
		}
	case 11:
		if tr != nil {
			m.remove(tr, op&0x10 != 0)
		}
	case 12:
		m.reopen()
	default:
		m.verify(fmt.Sprintf("op %d", len(m.ops)))
	}
}

func runSchedule(t *testing.T, data []byte) {
	m := newSchedModel(t)
	for i := 0; i+1 < len(data) && i < 120; i += 2 {
		m.step(data[i], data[i+1])
	}
	m.verify("end")
	m.reopen()
	m.verify("reopened")
}

func FuzzScheduleAgainstOracle(f *testing.F) {
	f.Add([]byte{1, 0, 4, 0, 1, 0, 0x37, 0, 1, 1, 4, 1, 12, 0})
	f.Add([]byte{1, 0, 1, 0, 6, 0, 1, 0, 0x17, 0, 9, 0, 6, 1, 12, 0, 13, 0})
	f.Add([]byte{0, 0, 1, 0, 1, 1, 7, 0, 0x1b, 0, 11, 2, 12, 0})
	f.Add([]byte{4, 0, 4, 0, 0x29, 0, 7, 0, 4, 1, 0x39, 1, 12, 0, 13, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		runSchedule(t, data)
	})
}

func (m *schedModel) settle(tr *schedTrunk) {
	x, err := m.s.Trunks.Head(tr.id)
	if err != nil {
		m.failf("head %s: %v", tr.id, err)
	}
	defer x.Close()
	if err := x.syncAll(); err != nil {
		m.failf("sync %s: %v", tr.id, err)
	}
}
