package cli

import (
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/term"
)

// NO_COLOR paints no colour, and a selected node still shows: by reverse video,
// which is not a colour.
func TestNoColorPagerPaintsNoColourAndStillShowsTheSelection(t *testing.T) {
	defer term.SetColorMode(term.ColorNever)()
	var out countingWriter
	in, lt := navInput(t, &out, true)
	in.consume([]byte("\x1b[H"))
	in.consume([]byte{0x0e})
	rows := lt.tr.lines()
	selected := 0
	for i, r := range rows {
		for _, seq := range strings.Split(r, "\x1b")[1:] {
			if sgrIsColour(seq) {
				t.Fatalf("NO_COLOR row %d carries colour %q: %q", i, seq[:min(len(seq), 14)], r)
			}
		}
		if strings.Contains(r, "\x1b[7m") && strings.TrimSpace(stripANSI(r)) != "" {
			selected++
		}
	}
	if selected == 0 {
		t.Fatalf("NO_COLOR: no row shows the selected node:\n%s", strings.Join(rows, "\n"))
	}
}

func sgrIsColour(seq string) bool {
	end := strings.IndexByte(seq, 'm')
	if end < 0 || !strings.HasPrefix(seq, "[") {
		return false
	}
	for _, p := range strings.Split(seq[1:end], ";") {
		switch {
		case p == "38", p == "48":
			return true
		case len(p) == 2 && (p[0] == '3' || p[0] == '4' || p[0] == '9') && p[1] >= '0' && p[1] <= '7':
			return true
		}
	}
	return false
}
