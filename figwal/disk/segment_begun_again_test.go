package disk

import (
	"errors"
	"testing"
)

func TestASegmentThatCouldNotBeBegunIsBegunAgain(t *testing.T) {
	refuse := false
	fault := errors.New("no header for now")
	l, err := Open(t.TempDir(), Options{SegmentSize: 64, OnSegmentOpen: func([]byte, [][]byte) ([]byte, error) {
		if refuse {
			return nil, fault
		}
		return []byte(`{}`), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	refuse = true
	idx := uint64(1)
	for ; idx < 50; idx++ {
		if err = l.Write(idx, []byte(`{"a":"xxxxxxxxxxxx"}`)); err != nil {
			break
		}
	}
	if !errors.Is(err, fault) {
		t.Fatalf("no segment was refused: %v", err)
	}
	refuse = false
	if err := l.Write(idx, []byte(`{"a":"again"}`)); err != nil {
		t.Fatalf("the segment is begun again: %v", err)
	}
	if got, err := l.Read(idx); err != nil || string(got) != `{"a":"again"}` {
		t.Fatalf("record %d reads %s, %v", idx, got, err)
	}
}
