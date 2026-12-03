package segment

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func scans(t *testing.T) *int {
	t.Helper()
	n := new(int)
	testFullScan = func(string) { *n++ }
	t.Cleanup(func() { testFullScan = nil })
	return n
}

func payloads(n int) [][]byte {
	var out [][]byte
	for i := range n {
		out = append(out, fmt.Appendf(nil, `{"n":%d,"text":"line %d"}`, i, i))
	}
	return out
}

func writtenSegment(t *testing.T, n int) (string, [][]byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "00000000000000000001.jsonl")
	return path, writeSegmentAt(t, path, payloads(n))
}

func writeSegmentAt(t *testing.T, path string, want [][]byte) [][]byte {
	t.Helper()
	s, err := Create(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range want {
		if _, err := s.Append(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return want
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
		t.Fatalf("a segment this process wrote and closed was scanned again on open (%d scans)", *n)
	}
	readsAll(t, s, want)
}

func TestASegmentReplacedWithTheSameSizeAndTimeIsScanned(t *testing.T) {
	path, _ := writtenSegment(t, 50)
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "00000000000000000001.jsonl")
	alt := payloads(50)
	for i := range alt {
		alt[i] = []byte(fmt.Sprintf(`{"n":%d,"text":"LINE %d"}`, i, i))
	}
	writeSegmentAt(t, other, alt)
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, old.ModTime(), old.ModTime()); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Size() != old.Size() || !fi.ModTime().Equal(old.ModTime()) {
		t.Fatalf("fixture: replacement differs in size or time (%d %v vs %d %v)", fi.Size(), fi.ModTime(), old.Size(), old.ModTime())
	}
	n := scans(t)
	s, err := OpenReadOnly(path, JSONLCodec{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if *n != 1 {
		t.Fatal("a different file under the same path, size and time was trusted with the old offsets")
	}
	readsAll(t, s, alt)
}

func TestAStampMatchesOnlyTheSameFileUnchanged(t *testing.T) {
	base := fileStamp{dev: 1, ino: 2, size: 3, mtime: 4, ctime: 5}
	if !base.matches(base) {
		t.Fatal("a stamp does not match itself")
	}
	for name, other := range map[string]fileStamp{
		"dev":   {dev: 9, ino: 2, size: 3, mtime: 4, ctime: 5},
		"ino":   {dev: 1, ino: 9, size: 3, mtime: 4, ctime: 5},
		"size":  {dev: 1, ino: 2, size: 9, mtime: 4, ctime: 5},
		"mtime": {dev: 1, ino: 2, size: 3, mtime: 9, ctime: 5},
		"ctime": {dev: 1, ino: 2, size: 3, mtime: 4, ctime: 9},
	} {
		if base.matches(other) {
			t.Fatalf("a stamp differing in %s matches", name)
		}
	}
}

func TestASegmentChangedSinceItWasVerifiedIsScanned(t *testing.T) {
	for _, change := range []string{"rewritten", "truncated", "torn-tail", "appended"} {
		t.Run(change, func(t *testing.T) {
			path, want := writtenSegment(t, 50)
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "rewritten":
				b, _ := os.ReadFile(path)
				if err := os.WriteFile(path, b, 0o644); err != nil {
					t.Fatal(err)
				}
			case "truncated":
				if err := os.Truncate(path, fi.Size()/2); err != nil {
					t.Fatal(err)
				}
				want = nil
			case "torn-tail":
				f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
				f.WriteString(`{"_hash":"tor`)
				f.Close()
			case "appended":
				s, err := Open(path, JSONLCodec{}, 1, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Append([]byte(`{"after":true}`)); err != nil {
					t.Fatal(err)
				}
				s.f.Close()
				want = append(want, []byte(`{"after":true}`))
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

func TestAReadOnlyOpenOfATornSegmentIsNotRemembered(t *testing.T) {
	path, want := writtenSegment(t, 20)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(`{"_hash":"tor`)
	f.Close()
	n := scans(t)
	for range 2 {
		s, err := OpenReadOnly(path, JSONLCodec{}, 1)
		if err != nil {
			t.Fatal(err)
		}
		readsAll(t, s, want)
		s.Close()
	}
	if *n != 2 {
		t.Fatalf("a torn segment opened read-only was trusted on its second open (%d scans, want 2)", *n)
	}
}

func TestAHandleWhoseFileGrewUnderItIsNotRemembered(t *testing.T) {
	path, want := writtenSegment(t, 20)
	a, err := Open(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Append([]byte(`{"by":"b"}`)); err != nil {
		t.Fatal(err)
	}
	b.f.Close()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	n := scans(t)
	s, err := OpenReadOnly(path, JSONLCodec{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if *n != 1 {
		t.Fatal("a handle whose file another handle extended was remembered as the whole file")
	}
	readsAll(t, s, append(want, []byte(`{"by":"b"}`)))
}

func TestAHeaderedSegmentKeepsItsHeaderWhenTrustedAndItsModeIsChecked(t *testing.T) {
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
	if *n != 0 {
		t.Fatal("a headered segment closed cleanly was scanned again")
	}
	if string(r.Header()) != `{"state":{"k":"v"}}` {
		t.Fatalf("header %s after a trusted open", r.Header())
	}
	readsAll(t, r, [][]byte{[]byte(`{"x":1}`)})
	r.Close()
	plain, err := OpenReadOnly(path, JSONLCodec{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if *n != 1 || plain.Count() != 2 {
		t.Fatalf("a headered segment opened without a header took the headered offsets (scans %d, count %d, want 1 and 2)", *n, plain.Count())
	}
}

func TestTheVerifiedSegmentsAreCappedByBytes(t *testing.T) {
	saved := verifiedCapBytes
	verifiedCapBytes = 4 << 10
	defer func() { verifiedCapBytes = saved }()
	dir := t.TempDir()
	var paths []string
	for i := range 20 {
		path := filepath.Join(dir, fmt.Sprintf("%020d.jsonl", i+1))
		writeSegmentAt(t, path, payloads(40))
		paths = append(paths, path)
	}
	verifiedSegments.Lock()
	held := verifiedSegments.bytes
	verifiedSegments.Unlock()
	if held > verifiedCapBytes {
		t.Fatalf("the verified segments hold %d bytes, over the %d cap", held, verifiedCapBytes)
	}
	n := scans(t)
	s, err := OpenReadOnly(paths[0], JSONLCodec{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if *n != 1 {
		t.Fatal("the oldest segment was still trusted after the cap evicted it")
	}
}

func TestAReadOnlyScanIsRememberedForTheNextOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "00000000000000000001.jsonl")
	s, err := Create(path, JSONLCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := payloads(30)
	for _, p := range want {
		if _, err := s.Append(p); err != nil {
			t.Fatal(err)
		}
	}
	s.f.Close()
	n := scans(t)
	for range 2 {
		r, err := OpenReadOnly(path, JSONLCodec{}, 1)
		if err != nil {
			t.Fatal(err)
		}
		readsAll(t, r, want)
		r.Close()
	}
	if *n != 1 {
		t.Fatalf("a whole read-only scan was not remembered (%d scans for two opens, want 1)", *n)
	}
}
