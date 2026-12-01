package cli

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func kindSnapshot() form.Snapshot {
	return form.FromMap(formKeys(
		"arias.top.id", `"aaa"`, "arias.top.mantra", `"top"`,
		"arias.top.forks.role.id", `"r1"`, "arias.top.forks.role.kind", `"form"`, "arias.top.forks.role.name", `"Lead"`, "arias.top.forks.role.target", `"bbb"`,
		"arias.top.forks.role.forks.mid.id", `"bbb"`, "arias.top.forks.role.forks.mid.mantra", `"mid"`,
		"arias.top.forks.role.forks.mid.forks.me.id", `"ccc"`,
		"arias.top.forks.role.forks.mid.forks.me.retired_at", `5`,
		"arias.top.forks.q.id", `"q1"`, "arias.top.forks.q.kind", `"form"`, "arias.top.forks.q.name", `"queue"`,
		"arias.vacant.id", `"r2"`, "arias.vacant.kind", `"form"`, "arias.vacant.name", `"Empty"`,
		"arias.other.id", `"ddd"`,
	))
}

func collapsed(forms bool) map[string]json.RawMessage {
	return maps.Collect(collapseKinds(ariasHint, kindSnapshot(), forms).All())
}

func TestTheFigarosViewDropsFormsAndReparentsTheirFigarosToTheNearestFigaro(t *testing.T) {
	got := collapsed(false)
	for key := range got {
		if strings.Contains(key, ".role") || strings.Contains(key, ".q.") || strings.Contains(key, "vacant") {
			t.Errorf("form row survives: %s", key)
		}
	}
	for _, want := range []string{"arias.top.forks.mid.id", "arias.top.forks.mid.forks.me.id", "arias.other.id"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %s in %v", want, keysOf(got))
		}
	}
}

func TestEveryRowCountsItsDirectChildrenOfTheViewsKindAndNothingAtZero(t *testing.T) {
	got := collapsed(false)
	want := map[string]string{
		"arias.top." + childCountKey:           "1",
		"arias.top.forks.mid." + childCountKey: "1",
	}
	for key, n := range want {
		if string(got[key]) != n {
			t.Errorf("%s = %s, want %s", key, got[key], n)
		}
	}
	for _, key := range []string{"arias.other." + childCountKey, "arias.top.forks.mid.forks.me." + childCountKey} {
		if _, ok := got[key]; ok {
			t.Errorf("%s shown at zero", key)
		}
	}
	forms := collapsed(true)
	if string(forms["arias.vacant."+childCountKey]) != "" {
		t.Errorf("vacant form counts children: %s", forms["arias.vacant."+childCountKey])
	}
}

func TestTheFormsViewListsEveryFormWithItsHolderOrUnheld(t *testing.T) {
	got := collapsed(true)
	for key := range got {
		if strings.Contains(key, ".mid") || strings.Contains(key, "arias.other") || strings.HasPrefix(key, "arias.top.id") {
			t.Errorf("figaro row survives: %s", key)
		}
	}
	for key, want := range map[string]string{
		"arias.role." + holderKey:   `"mid"`,
		"arias.q." + holderKey:      `"unheld"`,
		"arias.vacant." + holderKey: `"unheld"`,
	} {
		if string(got[key]) != want {
			t.Errorf("%s = %s, want %s; have %v", key, got[key], want, keysOf(got))
		}
	}
}

func TestFormsViewRowShowsHandleNameHolderAndCount(t *testing.T) {
	root := newFormRoot(collapseKinds(ariasHint, kindSnapshot(), true))
	s := &viewShape{hint: ariasHint, seeded: map[string]bool{}}
	var role *formNode
	for _, c := range root.kids() {
		for _, r := range c.kids() {
			if r.label == "role" {
				role = r
			}
		}
	}
	if role == nil {
		t.Fatal("role row missing")
	}
	s.heads = map[string]viewRowKey{role.path: {}}
	if peek, _ := s.peek(role); peek != "→ mid" {
		t.Errorf("peek %q", peek)
	}
	if title := s.title(role); title != "@Lead" {
		t.Errorf("title %q", title)
	}
}

func TestKOpensTheFormsViewAndIsBoundOnceInThePitLayers(t *testing.T) {
	var out countingWriter
	in, lt := navInput(t, &out, true)
	var line string
	lt.tr.command = func(s string) { line = s }
	in.consume([]byte{'K'})
	if line != "ls "+listFormsArg {
		t.Fatalf("K routed %q", line)
	}
	o, err := topologyArgs(tokenize(line))
	_, ok, _ := topologyFormPit(tokenize(line))
	if err != nil || !ok || !o.forms || !opensPit(line) {
		t.Fatalf("not the forms pit: %+v %v %v", o, ok, err)
	}
	if plain, _ := topologyArgs(tokenize("ls")); plain.forms {
		t.Fatal("plain ls shows forms")
	}
	n := 0
	for _, l := range defaultLayers {
		if l.modes&(inList|inPit|inTranscript) == 0 {
			continue
		}
		for _, b := range l.binds {
			for _, k := range strings.Fields(b.keys) {
				if k == "K" {
					n++
				}
			}
		}
	}
	if n != 1 {
		t.Fatalf("K is bound %d times", n)
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestAHierarchyRowShowsItsFigaroChildCountAndNothingAtZero(t *testing.T) {
	_, _, v, _ := pagerTopologyRig(t, "ls")
	rows := rowsByID(v.Items(160))
	mid := rows["here"+mountSep+"arias.top.forks.mid"].str()
	me := rows["here"+mountSep+"arias.top.forks.mid.forks.me"].str()
	if !strings.Contains(mid, "mid (1)") {
		t.Errorf("mid row has no child count: %q", mid)
	}
	if strings.Contains(me, "(") {
		t.Errorf("a childless row shows a count: %q", me)
	}
}
