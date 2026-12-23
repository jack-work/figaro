package disk

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/figwal/segment"
)

// A log that owns its prefix begins at its own first record, whatever the
// parent it was opened with begins at.
func TestALogThatOwnsItsPrefixBeginsAtItsOwnFirstRecord(t *testing.T) {
	root := t.TempDir()
	open := func(name string, base int, parent *Log) *Log {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if base > 0 {
			if err := os.WriteFile(filepath.Join(dir, forkMarkerName), fmt.Appendf(nil, "base=%d\n", base), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		l, err := Open(dir, Options{Codec: segment.JSONLCodec{}, Parent: parent})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l
	}
	write := func(l *Log, from, to uint64) {
		t.Helper()
		for i := from; i <= to; i++ {
			if err := l.Write(i, []byte(`{"r":1}`)); err != nil {
				t.Fatal(err)
			}
		}
	}
	top := open("top", 0, nil)
	middle := open("middle", 5, top)
	write(middle, 5, 6)
	cleared := open("cleared", 1, middle)
	if got := cleared.FirstIndex(); got != 0 {
		t.Errorf("a cleared log without records begins at %d, want 0", got)
	}
	write(cleared, 1, 3)
	if got := cleared.FirstIndex(); got != 1 {
		t.Errorf("a cleared log with records 1 to 3 begins at %d", got)
	}
	inheriting := open("inheriting", 7, middle)
	if got := inheriting.FirstIndex(); got != 5 {
		t.Errorf("a fork that inherits begins at %d, want its parent's 5", got)
	}
}
