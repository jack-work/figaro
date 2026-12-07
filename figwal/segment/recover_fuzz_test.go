package segment

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type damage int

const (
	damageTruncate damage = iota
	damageZeroExtend
	damageZeroTail
	damageFlip
	damageKinds
)

func (d damage) String() string {
	return [...]string{"truncate", "zero-extend", "zero-tail", "flip"}[d]
}

func fuzzPayloads(codec SegmentCodec, raw []byte) [][]byte {
	var out [][]byte
	for len(raw) > 0 && len(out) < 24 {
		n := int(raw[0]) % 40
		raw = raw[1:]
		if n > len(raw) {
			n = len(raw)
		}
		chunk := raw[:n]
		raw = raw[n:]
		if codec.Name() == "jsonl" {
			out = append(out, fmt.Appendf(nil, `{"k":"%x"}`, chunk))
		} else {
			out = append(out, append([]byte{'p'}, chunk...))
		}
	}
	return out
}

type recoverCase struct {
	codec    SegmentCodec
	payloads [][]byte
	kind     damage
	at       uint32
	extra    uint8
	written  []byte
}

// recoverAfterDamage writes the payloads, damages the closed file, reopens it
// and returns what survived, the frame ends, and the open error.
func recoverAfterDamage(t *testing.T, c *recoverCase) (got [][]byte, ends []int64, size int64, err error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "00001"+c.codec.FileExt())
	s, cerr := Create(path, c.codec, 1, 0)
	if cerr != nil {
		t.Fatal(cerr)
	}
	for _, p := range c.payloads {
		off, aerr := s.Append(p)
		if aerr != nil {
			t.Fatal(aerr)
		}
		_ = off
		ends = append(ends, s.Size())
	}
	size = s.Size()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	b, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	c.written = append([]byte(nil), b...)
	switch c.kind {
	case damageTruncate:
		if size > 0 {
			b = b[:int64(c.at)%(size+1)]
		}
	case damageZeroExtend:
		b = append(b, make([]byte, int(c.extra)+1)...)
	case damageZeroTail:
		if size > 0 {
			clear(b[zeroedFrom(b, int64(c.at)%size):])
		}
	case damageFlip:
		if size > 0 {
			b[int64(c.at)%size] ^= c.extra | 1
		}
	}
	if werr := os.WriteFile(path, b, 0o644); werr != nil {
		t.Fatal(werr)
	}
	r, err := Open(path, c.codec, 1, 0)
	if err != nil {
		return nil, ends, size, err
	}
	defer r.Close()
	for i := uint64(0); i < r.Count(); i++ {
		p, rerr := r.ReadIndex(i)
		if rerr != nil {
			t.Fatalf("read %d of %d recovered: %v", i, r.Count(), rerr)
		}
		got = append(got, append([]byte(nil), p...))
	}
	if _, aerr := r.Append(c.payloadAfter()); aerr != nil {
		t.Fatalf("append after recovery: %v", aerr)
	}
	return got, ends, size, nil
}

func (c recoverCase) payloadAfter() []byte {
	if c.codec.Name() == "jsonl" {
		return []byte(`{"after":true}`)
	}
	return []byte("after")
}

func framesWithin(ends []int64, limit int64) int {
	n := 0
	for _, e := range ends {
		if e <= limit {
			n++
		}
	}
	return n
}

func samePayload(codec SegmentCodec, a, b []byte) bool {
	if codec.Name() != "jsonl" {
		return bytes.Equal(a, b)
	}
	ha, _ := ValueHash(a)
	hb, _ := ValueHash(b)
	return ha == hb
}

// checkRecovered holds a recovery to the one promise a torn or damaged tail
// allows: what comes back is a prefix of what was written, and a frame wholly
// below the damage is never lost.
func checkRecovered(t *testing.T, c recoverCase, got [][]byte, ends []int64, size int64, err error) {
	t.Helper()
	for i, p := range got {
		if i >= len(c.payloads) {
			t.Fatalf("%s: recovered %d records from %d written: record %d (%q) was never written", c.kind, len(got), len(c.payloads), i, p)
		}
		if !samePayload(c.codec, p, c.payloads[i]) {
			t.Fatalf("%s: record %d came back as %q, written %q", c.kind, i, p, c.payloads[i])
		}
	}
	var keep int
	switch c.kind {
	case damageTruncate:
		limit := int64(0)
		if size > 0 {
			limit = int64(c.at) % (size + 1)
		}
		keep = framesWithin(ends, limit)
	case damageZeroExtend:
		keep = len(c.payloads)
	case damageZeroTail:
		limit := int64(0)
		if size > 0 {
			limit = zeroedFrom(c.written, int64(c.at)%size)
		}
		keep = framesWithin(ends, limit)
	case damageFlip:
		if err != nil {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("flip: refused with %v, want ErrCorrupt", err)
			}
			return
		}
		at := int64(0)
		if size > 0 {
			at = int64(c.at) % size
		}
		keep = framesWithin(ends, at)
		if len(got) == len(c.payloads) {
			return
		}
	}
	if err != nil {
		t.Fatalf("%s: open refused: %v", c.kind, err)
	}
	if len(got) != keep {
		t.Fatalf("%s: recovered %d records, want %d (of %d written)", c.kind, len(got), keep, len(c.payloads))
	}
}

func FuzzSegmentRecover(f *testing.F) {
	f.Add(uint8(0), uint8(damageTruncate), uint32(13), uint8(0), []byte("\x03abc\x05hello\x00"))
	f.Add(uint8(1), uint8(damageZeroExtend), uint32(0), uint8(30), []byte("\x03abc\x05hello"))
	f.Add(uint8(0), uint8(damageZeroExtend), uint32(0), uint8(15), []byte("\x03abc"))
	f.Add(uint8(1), uint8(damageFlip), uint32(7), uint8(4), []byte("\x03abc\x05hello\x02hi"))
	f.Add(uint8(0), uint8(damageZeroTail), uint32(9), uint8(0), []byte("\x03abc\x05hello\x02hi"))
	f.Fuzz(func(t *testing.T, codecSel, kind uint8, at uint32, extra uint8, raw []byte) {
		var codec SegmentCodec = BinaryCodec{}
		if codecSel%2 == 1 {
			codec = JSONLCodec{}
		}
		c := recoverCase{codec: codec, payloads: fuzzPayloads(codec, raw), kind: damage(kind) % damageKinds, at: at, extra: extra}
		got, ends, size, err := recoverAfterDamage(t, &c)
		checkRecovered(t, c, got, ends, size, err)
	})
}

func FuzzScanFramesContiguous(f *testing.F) {
	bin, _ := BinaryCodec{}.Frame(1, []byte("abc"))
	line, _ := JSONLCodec{}.Frame(1, []byte(`{"a":1}`))
	f.Add(uint8(0), bin)
	f.Add(uint8(1), line)
	f.Add(uint8(0), append(append([]byte{}, bin...), 0xff, 0xff, 0xff, 0x7f))
	f.Fuzz(func(t *testing.T, codecSel uint8, data []byte) {
		var codec SegmentCodec = BinaryCodec{}
		if codecSel%2 == 1 {
			codec = JSONLCodec{}
		}
		next := int64(0)
		err := codec.ScanFrames(bytes.NewReader(data), func(off int64, n int) error {
			if off != next {
				return fmt.Errorf("frame at %d, previous ended at %d", off, next)
			}
			if n <= 0 || off+int64(n) > int64(len(data)) {
				return fmt.Errorf("frame %d+%d outside %d bytes", off, n, len(data))
			}
			buf := append([]byte(nil), data...)
			if _, _, rerr := codec.ReadFrame(bytes.NewReader(buf), off, off+int64(n)); rerr != nil {
				return fmt.Errorf("scan accepted a frame ReadFrame refuses at %d: %v", off, rerr)
			}
			next = off + int64(n)
			return nil
		})
		var cf *CorruptFrameError
		if err != nil && !errors.As(err, &cf) {
			t.Fatal(err)
		}
	})
}

func zeroedFrom(b []byte, from int64) int64 {
	for from < int64(len(b)) && b[from] == 0 {
		from++
	}
	return from
}
