package segment

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func scans(t *testing.T) *int {
	t.Helper()
	n := new(int)
	testFullScan = func(string) { *n++ }
	t.Cleanup(func() { testFullScan = nil })
	return n
}

func writtenSegment(t *testing.T, n int) (string, [][]byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "00000000000000000001.jsonl")
	s, err := Create(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	var want [][]byte
	for i := range n {
		p := fmt.Appendf(nil, `{"n":%d,"text":"line %d"}`, i, i)
		if _, err := s.Append(p); err != nil {
			t.Fatal(err)
		}
		want = append(want, p)
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path, want
}

func readsAll(t *testing.T, s *Segment, want [][]byte) {
	t.Helper()
	if s.Count() != uint64(len(want)) {
		t.Fatalf("count %d, want %d", s.Count(), len(want))
	}
	for i, w := range want {
		got, err := s.ReadIndex(uint64(i))
		if err != nil || string(got) != string(w) {
			t.Fatalf("entry %d reads %s (err %v), want %s", i, got, err, w)
		}
	}
}

func TestASegmentVerifiedOnceReopensWithoutAScan(t *testing.T) {
	path, want := writtenSegment(t, 200)
	n := scans(t)
	s, err := Open(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if *n != 0 {
		t.Fatalf("a segment closed cleanly was scanned again on open (%d scans)", *n)
	}
	readsAll(t, s, want)
	if _, err := s.Append([]byte(`{"after":true}`)); err != nil {
		t.Fatal(err)
	}
	r, err := OpenReadOnly(path, JSONLCodec{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if *n != 1 {
		t.Fatalf("a segment appended to after its mark was trusted (%d scans, want 1)", *n)
	}
	readsAll(t, r, append(want, []byte(`{"after":true}`)))
}

func TestASegmentChangedSinceItWasVerifiedIsScanned(t *testing.T) {
	for _, change := range []string{"rewritten", "truncated", "torn-tail"} {
		t.Run(change, func(t *testing.T) {
			path, want := writtenSegment(t, 50)
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "rewritten":
				b, _ := os.ReadFile(path)
				time.Sleep(10 * time.Millisecond)
				if err := os.WriteFile(path, b, 0o644); err != nil {
					t.Fatal(err)
				}
			case "truncated":
				time.Sleep(10 * time.Millisecond)
				if err := os.Truncate(path, fi.Size()/2); err != nil {
					t.Fatal(err)
				}
				want = nil
			case "torn-tail":
				f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
				f.WriteString(`{"_hash":"tor`)
				f.Close()
			}
			n := scans(t)
			s, err := OpenReadOnly(path, JSONLCodec{}, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if *n != 1 {
				t.Fatalf("a segment %s since it was verified was trusted without a scan", change)
			}
			if want != nil {
				readsAll(t, s, want)
			}
		})
	}
}

func TestAHeaderedSegmentKeepsItsHeaderWhenTrusted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "00000000000000000001.jsonl")
	s, err := Create(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteHeader([]byte(`{"state":{"k":"v"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append([]byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	n := scans(t)
	r, err := OpenHeadered(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if *n != 0 {
		t.Fatal("a headered segment closed cleanly was scanned again")
	}
	if string(r.Header()) != `{"state":{"k":"v"}}` {
		t.Fatalf("header %s after a trusted open", r.Header())
	}
	readsAll(t, r, [][]byte{[]byte(`{"x":1}`)})
}
