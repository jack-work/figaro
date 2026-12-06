package aria

import (
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
	srv "github.com/jack-work/figaro/internal/livelog/aria"
)

func prose(text string) []livedoc.Node {
	return []livedoc.Node{{Type: livedoc.NodeProse, Role: livedoc.RoleOutput, Markdown: text}}
}

func openText(t *testing.T, c *Client) string {
	t.Helper()
	m := c.Open()
	if m == nil {
		t.Fatal("no open turn")
	}
	var b strings.Builder
	for _, n := range m.Nodes {
		b.WriteString(n.Markdown)
	}
	return b.String()
}

// #202: a push the client receives after a read that already covered its
// version must not splice its text a second time.
func TestAPushedDeltaThatAReadCoveredIsNotAppliedAgain(t *testing.T) {
	s := srv.NewServer()
	var pushed []Page
	s.Subscribe(func(p Page) { pushed = append(pushed, p) })
	s.OpenTurn(1)
	for _, text := range []string{"Hel", "Hello", "Hello, wor"} {
		s.Update(nil, prose(text), 0)
	}
	if len(pushed) != 3 {
		t.Fatalf("want 3 pushed frames, got %d", len(pushed))
	}

	c := NewClient()
	c.Apply(pushed[0], Quiet)
	read := s.Read(Anchor{Turn: 1}, 1<<20)
	if len(read.Parts) != 1 || len(read.Parts[0].Nodes) == 0 || read.Parts[0].Live == nil || read.Parts[0].Live.V != 2 {
		t.Fatalf("the read must carry the open turn at v2: %+v", read)
	}
	c.Apply(read, Quiet)
	c.OnDesync = func(lt int) { t.Errorf("a covered push is not a desync (lt %d)", lt) }
	c.Apply(pushed[1], Notify)
	c.Apply(pushed[2], Notify)
	if got := openText(t, c); got != "Hello, wor" {
		t.Fatalf("after late pushes the read covered: %q", got)
	}

	s.Update(nil, prose("Hello, world"), 0)
	c.Apply(pushed[3], Quiet)
	if got := openText(t, c); got != "Hello, world" {
		t.Fatalf("a push past the read is still applied: %q", got)
	}
}

func TestANewRoundOfTheSameTurnRestartsItsVersionsAndIsApplied(t *testing.T) {
	s := srv.NewServer()
	var pushed []Page
	s.Subscribe(func(p Page) { pushed = append(pushed, p) })
	s.OpenTurn(1)
	for _, text := range []string{"a", "ab", "abc"} {
		s.Update(nil, prose(text), 0)
	}
	c := NewClient()
	c.Apply(s.Read(Anchor{Turn: 1}, 1<<20), Quiet)
	s.Close()
	s.OpenTurn(1)
	for _, text := range []string{"abc", "abcd", "abcde"} {
		s.Update(nil, prose(text), 0)
	}
	for _, p := range pushed[3:] {
		c.Apply(p, Quiet)
	}
	if got := openText(t, c); got != "abcde" {
		t.Fatalf("second round: %q", got)
	}
}
