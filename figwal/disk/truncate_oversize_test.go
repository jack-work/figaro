package disk

import (
	"fmt"
	"strings"
	"testing"
)

// The limit is for new segments. A segment written under a larger one is cut
// where it was asked, and the log opens after it.
func TestACutKeepsTheHeadOfASegmentLargerThanTheLimit(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{SegmentSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i <= 6; i++ {
		if err := l.Write(i, fmt.Appendf(nil, `"%d%s"`, i, strings.Repeat("x", 1000))); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"cut", "opened again"} {
		if l, err = Open(dir, Options{SegmentSize: 1500}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if err := l.TruncateFrom(5); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if last := l.LastIndex(); last != 4 {
			t.Fatalf("%s: %d records, want 4", step, last)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
