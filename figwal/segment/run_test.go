package segment

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func body(i int) []byte { return fmt.Appendf(nil, `{"i":%d}`, i) }

func runSegment(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "00000000000000000011.jsonl")
	s, err := Create(path, JSONLCodec{}, 11, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteHeader([]byte(`{"_span":4,"state":true}`)); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		span uint64
		body []byte
	}{{1, body(11)}, {5, body(16)}, {1, body(17)}, {3, []byte(`{}`)}} {
		if _, err := s.AppendRun(r.span, r.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestARunKeepsTheNumbersOfTheVersionsAroundIt(t *testing.T) {
	path := runSegment(t)
	check := func(t *testing.T, s *Segment) {
		t.Helper()
		if string(s.Header()) != `{"_span":4,"state":true}` {
			t.Fatalf("header %s", s.Header())
		}
		if s.Count() != 10 || s.LastIndex() != 20 {
			t.Fatalf("count %d, last %d", s.Count(), s.LastIndex())
		}
		for idx, want := range map[uint64]string{11: `{"i":11}`, 17: `{"i":17}`} {
			if got, err := s.ReadIndex(idx - 11); err != nil || string(got) != want {
				t.Fatalf("version %d = %s, %v", idx, got, err)
			}
		}
		for _, idx := range []uint64{12, 14, 16, 18, 20} {
			if got, err := s.ReadIndex(idx - 11); !errors.Is(err, ErrCompacted) {
				t.Fatalf("version %d = %s, %v; want ErrCompacted", idx, got, err)
			}
		}
		if _, err := s.ReadIndex(10); !errors.Is(err, ErrOutOfRange) {
			t.Fatalf("past the end: %v", err)
		}
		r, err := s.RunAt(14)
		if err != nil || r.First != 12 || r.Last != 16 {
			t.Fatalf("run at 14 = %+v, %v", r, err)
		}
		if got, err := s.ReadRun(r); err != nil || string(got) != `{"i":16}` {
			t.Fatalf("run record = %s, %v", got, err)
		}
		if got, err := s.ReadRun(s.Runs()[3]); err != nil || string(got) != `{}` {
			t.Fatalf("empty run record = %s, %v", got, err)
		}
	}
	for _, how := range []string{"scanned", "from the verified cache"} {
		t.Run(how, func(t *testing.T) {
			s, err := OpenReadOnlyHeadered(path, JSONLCodec{}, 11)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			check(t, s)
		})
	}
	s, err := OpenHeadered(path, JSONLCodec{}, 11, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Append(body(21)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadIndex(10); err != nil || string(got) != `{"i":21}` {
		t.Fatalf("appended after a run = %s, %v", got, err)
	}
}

func TestADamagedRunIsNotRead(t *testing.T) {
	for name, damage := range map[string][2]string{
		"span changed":  {`"_span":5`, `"_span":4`},
		"span dropped":  {`"_span":5,`, ``},
		"index changed": {`"_idx":16`, `"_idx":15`},
	} {
		t.Run(name, func(t *testing.T) {
			path := runSegment(t)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			hurt := bytes.Replace(raw, []byte(damage[0]), []byte(damage[1]), 1)
			if bytes.Equal(hurt, raw) {
				t.Fatal("control: nothing was damaged")
			}
			if err := os.WriteFile(path, hurt, 0o600); err != nil {
				t.Fatal(err)
			}
			if s, err := OpenReadOnlyHeadered(path, JSONLCodec{}, 11); err == nil {
				s.Close()
				t.Fatal("a damaged run opened")
			}
		})
	}
}

func TestOnlyARunCodecTakesARun(t *testing.T) {
	s, err := Create(filepath.Join(t.TempDir(), "s.seg"), BinaryCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.AppendRun(2, []byte("x")); !errors.Is(err, ErrNoRuns) {
		t.Fatalf("binary run: %v", err)
	}
	if _, err := (JSONLCodec{}).Frame(3, []byte(`{"_span":2}`)); !errors.Is(err, ErrReservedKey) {
		t.Fatalf("reserved key: %v", err)
	}
}
