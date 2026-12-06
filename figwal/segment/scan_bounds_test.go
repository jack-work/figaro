package segment

import (
	"bytes"
	"encoding/binary"
	"errors"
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
