package segment

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBinaryScanOfAHugeTornLengthStaysSmall(t *testing.T) {
	var hdr [headerSize]byte
	binary.LittleEndian.PutUint32(hdr[0:4], 1<<31)
	data := append(hdr[:], "torn"...)
	before := totalAlloc()
	if err := (BinaryCodec{}).ScanFrames(bytes.NewReader(data), func(int64, int) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if grew := totalAlloc() - before; grew > 1<<20 {
		t.Fatalf("scanning a 12-byte torn tail allocated %d bytes", grew)
	}
}

func totalAlloc() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}

type failingReader struct {
	data []byte
	fail int
	off  int
}

var errDisk = errors.New("input/output error")

func (r *failingReader) Read(p []byte) (int, error) {
	if r.off >= r.fail {
		return 0, errDisk
	}
	n := copy(p[:min(len(p), r.fail-r.off)], r.data[r.off:])
	r.off += n
	return n, nil
}

func TestBinaryScanReportsADiskErrorInsideAPayload(t *testing.T) {
	a, _ := BinaryCodec{}.Frame(1, []byte("first"))
	b, _ := BinaryCodec{}.Frame(2, []byte("second, longer"))
	data := append(append([]byte{}, a...), b...)
	r := &failingReader{data: data, fail: len(a) + headerSize + 3}
	err := (BinaryCodec{}).ScanFrames(r, func(int64, int) error { return nil })
	if !errors.Is(err, errDisk) {
		t.Fatalf("a read error inside a payload came back as %v; recovery would truncate it as a torn tail", err)
	}
}

func TestBinaryRecoveryReadsAZeroFilledTailAsTorn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "00001.seg")
	s, err := Create(path, BinaryCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append([]byte("kept")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(make([]byte, 4096))
	f.Close()
	r, err := Open(path, BinaryCodec{}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.Count() != 1 {
		t.Fatalf("a zero-filled tail recovered as %d records, want the 1 written", r.Count())
	}
}

func TestBinaryCodecRefusesAnEmptyPayload(t *testing.T) {
	if _, err := (BinaryCodec{}).Frame(1, nil); !errors.Is(err, ErrEmptyFrame) {
		t.Fatalf("framing an empty payload: %v", err)
	}
}
