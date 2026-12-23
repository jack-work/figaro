package disk

import (
	"os"
	"testing"

	"github.com/jack-work/figaro/figwal/segment"
)

// A sealed segment that does not open for a passing reason opens when it is
// read again: the log lives on for days, the reason may not.
func TestASealedSegmentThatOpensLateIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	open := func() *Log {
		t.Helper()
		l, err := Open(dir, Options{Codec: segment.JSONLCodec{}, SegmentSize: 64})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open()
	for i := uint64(1); i <= 6; i++ {
		if err := l.Write(i, []byte(`{"r":"a record"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = open()
	defer l.Close()
	if len(l.sealed) == 0 || l.sealed[0].loaded() != nil {
		t.Fatalf("%d sealed segments, want some and the first one not open yet", len(l.sealed))
	}
	path := l.sealed[0].Path()
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Read(1); err == nil {
		t.Fatal("a segment that is not there was read")
	}
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Read(1); err != nil {
		t.Errorf("the segment is back and does not read: %v", err)
	}
}
