package segment

import (
	"bytes"
	"encoding/binary"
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
