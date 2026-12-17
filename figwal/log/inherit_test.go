package log

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/figwal/segment"
)

func num(v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v) }

func unum(b []byte) uint64 {
	if len(b) < 8 {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}

func sumFold(prev []byte, sealed [][]byte) ([]byte, error) {
	sum := unum(prev)
	for _, e := range sealed {
		sum += unum(e)
	}
	return num(sum), nil
}

func TestAWriteThroughTheLogIsNotHeldBehindAConversionResolvingItsParent(t *testing.T) {
	var gate atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	fold := func(prev []byte, sealed [][]byte) ([]byte, error) {
		if sealed == nil && gate.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return sumFold(prev, sealed)
	}
	opts := Options{Codec: segment.BinaryCodec{}, SegmentSize: 4096, OnSegmentOpen: fold}
	parent, err := Open(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	for i := uint64(1); i <= 3; i++ {
		if err := parent.Write(i, num(i)); err != nil {
			t.Fatal(err)
		}
	}
	child, err := forkChild(parent, 4, "c", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Write(4, num(4)); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Parent, opts.InheritByRef = parent.inner, true
	child, err = Open(filepath.Join(parent.inner.Dir(), "c"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	defer unblock()
	gate.Store(true)
	converted := make(chan error, 1)
	go func() {
		_, err := child.InheritOwnWatermark(bytes.Equal)
		converted <- err
	}()
	<-entered
	wrote := make(chan error, 1)
	go func() { wrote <- child.Write(5, num(5)) }()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write through the log waited for a conversion resolving the parent's state")
	}
	unblock()
	if err := <-converted; err != nil {
		t.Fatal(err)
	}
	if err := child.Sync(); err != nil {
		t.Fatal(err)
	}
	got, err := child.Disk().StateAt(5)
	if err != nil {
		t.Fatal(err)
	}
	if unum(got) != 15 {
		t.Fatalf("state at 5 is %d, want 15", unum(got))
	}
}
