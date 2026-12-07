package xwal

import (
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (m *schedModel) syncEverything() map[string]int64 {
	for _, tr := range m.live() {
		x, err := m.s.Trunks.Head(tr.id)
		if err != nil {
			m.failf("head %s: %v", tr.id, err)
		}
		err = x.syncAll()
		x.Close()
		if err != nil {
			m.failf("sync %s: %v", tr.id, err)
		}
	}
	sizes := map[string]int64{}
	filepath.WalkDir(m.dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, ierr := d.Info(); ierr == nil {
				sizes[p] = fi.Size()
			}
		}
		return nil
	})
	return sizes
}

func (m *schedModel) snapshot() map[string]schedTrunk {
	out := map[string]schedTrunk{}
	for _, tr := range m.live() {
		c := *tr
		c.main, c.notes, c.tape = slices.Clone(tr.main), slices.Clone(tr.notes), slices.Clone(tr.tape)
		out[tr.id] = c
	}
	return out
}

// crashImage copies the store as a power cut would leave it: every file is
// whole up to its size at the last full sync, and anything written after it
// may be missing, torn, or read back as zeros. A new file other than a segment
// is a marker the store writes by synced rename, so it is either whole or gone.
func crashImage(t *testing.T, src string, durable map[string]int64, rng *rand.Rand) (string, []string) {
	dst := t.TempDir()
	var notes []string
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		floor, known := durable[p]
		if known && int64(len(b)) <= floor {
			return os.WriteFile(out, b, 0o644)
		}
		if !known && !isSegmentFile(rel) {
			if rng.Intn(3) == 0 {
				notes = append(notes, fmt.Sprintf("lost %s", rel))
				return nil
			}
			return os.WriteFile(out, b, 0o644)
		}
		if !known {
			floor = 0
			if rng.Intn(3) == 0 {
				notes = append(notes, fmt.Sprintf("lost %s", rel))
				return nil
			}
		}
		cut := floor + rng.Int63n(int64(len(b))-floor+1)
		b = b[:cut]
		switch rng.Intn(4) {
		case 3:
			if cut > floor {
				from := floor + rng.Int63n(cut-floor)
				to := from + rng.Int63n(cut-from) + 1
				clear(b[from:to])
				notes = append(notes, fmt.Sprintf("%s: cut to %d, a hole of zeros over [%d,%d) (durable %d)", rel, cut, from, to, floor))
			}
		case 1:
			z := rng.Intn(64) + 1
			b = append(b, make([]byte, z)...)
			notes = append(notes, fmt.Sprintf("%s: cut to %d of the tail past %d, %d zeros after", rel, cut, floor, z))
		case 2:
			if cut > floor {
				from := floor + rng.Int63n(cut-floor)
				clear(b[from:])
				notes = append(notes, fmt.Sprintf("%s: cut to %d, zeros from %d (durable %d)", rel, cut, from, floor))
			}
		default:
			notes = append(notes, fmt.Sprintf("%s: cut to %d (durable %d)", rel, cut, floor))
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst, notes
}

func isPrefix[T any](short, long []T, eq func(a, b T) bool) bool {
	if len(short) > len(long) {
		return false
	}
	for i := range short {
		if !eq(short[i], long[i]) {
			return false
		}
	}
	return true
}

func runCrashImage(t *testing.T, seed int64, before, after []byte) {
	m := newSchedModel(t)
	for i := 0; i+1 < len(before) && i < 80; i += 2 {
		m.step(before[i], before[i+1])
	}
	durable := m.syncEverything()
	synced := m.snapshot()
	m.logf("sync everything")
	for i := 0; i+1 < len(after) && i < 40; i += 2 {
		tr := m.pick(after[i+1] &^ 0x80)
		if tr == nil {
			continue
		}
		switch after[i] % 3 {
		case 0:
			m.appendMain(tr)
		case 1:
			m.appendNote(tr, after[i+1])
		default:
			m.appendTape(tr)
		}
	}
	rng := rand.New(rand.NewSource(seed))
	img, damage := crashImage(t, m.dir, durable, rng)
	for _, d := range damage {
		m.logf("image: %s", d)
	}
	s, err := OpenStore(img, schedOptions())
	if err != nil {
		m.failf("open crash image: %v", err)
	}
	defer s.Close()
	m.s, s = s, m.s
	defer func() { m.s, s = s, m.s }()
	for id, at := range synced {
		now := m.byID[id]
		if _, ok := m.s.HeadNode(id); !ok {
			m.failf("crash image: %s, synced, is gone", id)
		}
		rs, err := m.s.RecordsFrom(id, "main", 0, 0)
		if err != nil {
			m.failf("crash image: read main %s: %v", id, err)
		}
		var main []string
		for _, r := range rs {
			main = append(main, string(r.Payload))
		}
		eqS := func(a, b string) bool { return a == b }
		if !isPrefix(at.main, main, eqS) || !isPrefix(main, now.main, eqS) {
			m.failf("crash image: %s main %q, synced %q, written %q", id, main, at.main, now.main)
		}
		var notes []schedNote
		for _, r := range m.readChannel(id, schedNotes) {
			notes = append(notes, schedNote{mainLT: r.MainLT, payload: r.Payload})
		}
		eqN := func(a, b schedNote) bool { return a.mainLT == b.mainLT && string(a.payload) == string(b.payload) }
		floor := coherentFloor(at.notes, uint64(len(main)))
		if !isPrefix(floor, notes, eqN) || !isPrefix(notes, now.notes, eqN) {
			m.failf("crash image: %s notes %d, synced %d (%d below main tail %d), written %d", id, len(notes), len(at.notes), len(floor), len(main), len(now.notes))
		}
		var tape []string
		for _, r := range m.readChannel(id, schedTape) {
			tape = append(tape, string(r.Payload))
		}
		if !isPrefix(at.tape, tape, eqS) || !isPrefix(tape, now.tape, eqS) {
			m.failf("crash image: %s tape %q, synced %q, written %q", id, tape, at.tape, now.tape)
		}
	}
}

func FuzzCrashImageAfterSync(f *testing.F) {
	f.Add(int64(1), []byte{1, 0, 4, 0, 6, 0}, []byte{0, 0, 1, 0, 2, 0, 0, 0})
	f.Add(int64(2), []byte{1, 0, 0x17, 0, 4, 1, 12, 0}, []byte{0, 1, 1, 1, 0, 0, 2, 1})
	f.Add(int64(3), []byte{1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0}, []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, seed int64, before, after []byte) {
		runCrashImage(t, seed, before, after)
	})
}

func coherentFloor(notes []schedNote, mainTail uint64) []schedNote {
	n := 0
	for n < len(notes) && notes[n].mainLT <= mainTail {
		n++
	}
	return notes[:n]
}

func isSegmentFile(rel string) bool {
	return strings.HasSuffix(rel, ".jsonl") || strings.HasSuffix(rel, ".seg")
}
