package xwal

import (
	"errors"
	"strings"
	"testing"
)

func TestAMoveCarriesTheSourcesUnsyncedTailBeforeItRemovesTheSource(t *testing.T) {
	m := newMoveFixture(t)
	turn(t, m.src, m.c, 500)
	if _, _, err := m.src.Append(m.c, 0, []byte(`"late"`), nil); err != nil {
		t.Fatal(err)
	}
	live := viewOf(t, m.src, m.c)
	e := m.export(t, m.c)
	digest, _ := e.Digest()
	g, err := m.dst.BeginGraft("0123abcd", e.Component)
	if err != nil {
		t.Fatal(err)
	}
	ship(t, e, g, 97)
	if err := g.Commit(digest); err != nil {
		t.Fatal(err)
	}
	if _, err := m.src.RemoveComponent(e.Component, "0123abcd"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.src.Head(m.c); !errors.Is(err, ErrUnknownTrunk) {
		t.Fatalf("the source still holds the moved trunk: %v", err)
	}
	got := viewOf(t, m.dst, m.c)
	for ch, rs := range live.Records {
		if len(got.Records[ch]) != len(rs) {
			t.Errorf("channel %s: the source had %d records, the moved trunk has %d", ch, len(rs), len(got.Records[ch]))
		}
	}
	if ir := got.Records["ir"]; len(ir) == 0 || !strings.Contains(ir[len(ir)-1], "late") {
		t.Error("the moved trunk lacks the source's last, unsynced record")
	}
}
