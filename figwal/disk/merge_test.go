package disk

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/figwal/segment"
)

type sumState struct {
	Sum int `json:"sum"`
}

func sumObjects(prev []byte, sealed [][]byte) ([]byte, error) {
	var s sumState
	if len(prev) > 0 {
		if err := json.Unmarshal(prev, &s); err != nil {
			return nil, err
		}
	}
	for _, raw := range sealed {
		var v sumState
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		s.Sum += v.Sum
	}
	return json.Marshal(s)
}

type sumMerger struct{ run [][]byte }

func (*sumMerger) Pass([]byte) error { return nil }

func (m *sumMerger) Add(record []byte) error {
	m.run = append(m.run, record)
	return nil
}

func (m *sumMerger) Net() ([]byte, error) {
	run := m.run
	m.run = nil
	return sumObjects(nil, run)
}

func summedLog(t *testing.T, dir string) *Log {
	t.Helper()
	l, err := Open(dir, Options{SegmentSize: 600, Codec: segment.JSONLCodec{}, OnSegmentOpen: sumObjects})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func mergeAll(t *testing.T, l *Log, pins ...uint64) (merged int) {
	t.Helper()
	err := l.MergeAll(MergePins{Versions: pins}, func([]byte) (Merging, error) { return &sumMerger{}, nil }, func(p *MergePlan) (bool, error) {
		merged += p.Segments
		if err := l.WriteMerge(p); err != nil {
			return false, err
		}
		return l.SwapMerge(p)
	})
	if err != nil {
		t.Fatal(err)
	}
	return merged
}

func TestAMergedSegmentCutsOnlyWhereARunEnds(t *testing.T) {
	const pin = 16
	for name, tc := range map[string]struct {
		cut     uint64
		refused bool
	}{
		"after the held version":  {cut: pin + 1},
		"at the held version":     {cut: pin},
		"in the run behind it":    {cut: pin + 3, refused: true},
		"in the run before it":    {cut: pin - 1, refused: true},
		"in a segment not merged": {cut: 78},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := summedLog(t, dir)
			sums := map[uint64]string{}
			total := 0
			for i := uint64(1); i <= 80; i++ {
				total += int(i)
				sums[i] = fmt.Sprintf(`{"sum":%d}`, total)
				if err := l.Write(i, fmt.Appendf(nil, `{"sum":%d}`, i)); err != nil {
					t.Fatal(err)
				}
			}
			if n := mergeAll(t, l, pin); n < 3 {
				t.Fatalf("only %d segments merged", n)
			}
			if n := mergeAll(t, l, pin); n != 0 {
				t.Fatalf("a second pass merged %d", n)
			}
			check := func(l *Log, at uint64) {
				t.Helper()
				if got, err := l.StateAt(at); err != nil || string(got) != sums[at] {
					t.Fatalf("state at %d = %s, %v; want %s", at, got, err, sums[at])
				}
			}
			check(l, pin)
			check(l, 80)
			err := l.TruncateFrom(tc.cut)
			if tc.refused {
				if !errors.Is(err, ErrCompacted) {
					t.Fatalf("cut at %d: %v; want ErrCompacted", tc.cut, err)
				}
				check(l, 80)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if l.LastIndex() != tc.cut-1 {
				t.Fatalf("last %d after a cut at %d", l.LastIndex(), tc.cut)
			}
			check(l, tc.cut-1)
			if err := l.Write(tc.cut, []byte(`{"sum":1}`)); err != nil {
				t.Fatal(err)
			}
			l.Close()
			again := summedLog(t, dir)
			check(again, tc.cut-1)
			if again.LastIndex() != tc.cut {
				t.Fatalf("reopened: last %d, want %d", again.LastIndex(), tc.cut)
			}
		})
	}
}

// Killed after the rename and before the last removal, the merged file says
// more than its name and the names after it. The held states read, nothing is
// cut inside the run, and the next pass takes the files that are left.
func TestTheFilesAKilledMergeLeftAreTakenByTheNext(t *testing.T) {
	const pin = 40
	dir := t.TempDir()
	l := summedLog(t, dir)
	sums := map[uint64]string{}
	total := 0
	for i := uint64(1); i <= 120; i++ {
		total += int(i)
		sums[i] = fmt.Sprintf(`{"sum":%d}`, total)
		if err := l.Write(i, fmt.Appendf(nil, `{"sum":%d}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	old := map[string][]byte{}
	bases := l.SegmentBaseIndexes()
	for _, base := range bases {
		raw, err := os.ReadFile(filepath.Join(dir, l.segName(base)))
		if err != nil {
			t.Fatal(err)
		}
		old[l.segName(base)] = raw
	}
	mergeAll(t, l, pin)
	files := func() (n int) {
		for name := range old {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				n++
			}
		}
		return n
	}
	whole := files()
	if whole >= len(bases)-1 {
		t.Fatalf("%d files of %d after a merge", whole, len(bases))
	}
	l.Close()
	var left uint64
	for i, base := range bases[1:] {
		name := filepath.Join(dir, l.segName(base))
		if _, err := os.Stat(name); err != nil {
			if err := os.WriteFile(name, old[filepath.Base(name)], 0o644); err != nil {
				t.Fatal(err)
			}
			left = bases[i+1]
		}
	}
	check := func(l *Log, when string) {
		t.Helper()
		for _, at := range []uint64{pin, 120} {
			if got, err := l.StateAt(at); err != nil || string(got) != sums[at] {
				t.Fatalf("%s: state at %d = %s, %v; want %s", when, at, got, err, sums[at])
			}
		}
	}
	l = summedLog(t, dir)
	check(l, "killed")
	if err := l.TruncateFrom(left); !errors.Is(err, ErrCompacted) {
		t.Fatalf("a cut at %d, inside the run: %v", left, err)
	}
	mergeAll(t, l, pin)
	check(l, "merged again")
	if n := files(); n != whole {
		t.Fatalf("%d files after the second pass, want %d", n, whole)
	}
}
