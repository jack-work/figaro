package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/keyconf"
)

func countedPosition(in *interactiveInput) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	tr := in.lt.tr
	row, _ := tr.pit.selected()
	return fmt.Sprintf("offset %d follow %v selection %v %v visual %v %v draft %d row %q pending %q count %d keyCount %d",
		tr.offset, tr.follow, tr.selection.active, tr.selection.focus.nodeRef, tr.visual.on, tr.visual.cursor,
		tr.draft.cursor, row.id, tr.pending, tr.count, tr.keyCount)
}

func waitForPages(in *interactiveInput) {
	for {
		in.mu.Lock()
		done, busy := in.pageDone, in.pageInFlight
		in.mu.Unlock()
		if !busy {
			return
		}
		<-done
	}
}

func TestANumberBeforeAKeyRepeatsIt(t *testing.T) {
	var f struct {
		Same []struct{ Name, First, Keys, As string }
		Bar  []struct{ Keys, Count string }
	}
	raw, err := os.ReadFile("testdata/key_count.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	after := func(t *testing.T, keys ...string) *interactiveInput {
		in, _ := navInput(t, &countingWriter{}, true)
		in.tc = newRecordingTerminal()
		for _, k := range keys {
			in.consume([]byte(k))
			waitForPages(in)
		}
		return in
	}
	for _, c := range f.Same {
		t.Run(c.Name, func(t *testing.T) {
			got, want := countedPosition(after(t, c.First, c.Keys)), countedPosition(after(t, c.First, c.As))
			if got != want {
				t.Errorf("%q\n got %s\nwant %s", c.Keys, got, want)
			}
		})
	}
	for _, c := range f.Bar {
		t.Run("bar after "+c.Keys, func(t *testing.T) {
			in := after(t, c.Keys)
			in.mu.Lock()
			defer in.mu.Unlock()
			rule, _ := in.lt.tr.footerRows(in.lt.tr.index.total, 6)
			if in.lt.tr.countText() != c.Count || c.Count != "" && !strings.Contains(rule, " "+c.Count+"  ") {
				t.Errorf("count %q, want %q, on the bar %q", in.lt.tr.countText(), c.Count, rule)
			}
		})
	}
}

func TestEscDropsTheNumberAndNothingElse(t *testing.T) {
	in, lt := navInput(t, &countingWriter{}, true)
	in.consume([]byte("v5"))
	lt.tr.key(0x1b)
	if lt.tr.count != 0 || !lt.tr.visual.on {
		t.Fatalf("count %d, visual mode %v", lt.tr.count, lt.tr.visual.on)
	}
}

func TestADigitOfYoursKeepsItsMeaning(t *testing.T) {
	if diags := withUserKeys(t, binds("user", "5", "half-up")); len(diags) > 0 {
		t.Fatal(diags)
	}
	in, lt := navInput(t, &countingWriter{}, true)
	in.consume([]byte("5"))
	mine := countedPosition(in)
	in, _ = navInput(t, &countingWriter{}, true)
	in.consume([]byte("u"))
	if want := countedPosition(in); mine != want || lt.tr.count != 0 {
		t.Fatalf("5 went to %s, want %s", mine, want)
	}
}

func TestANumberReachesAnActionBoundAsACommand(t *testing.T) {
	if diags := withUserKeys(t, keyconf.File{Bind: map[string]map[string]string{"user": {"J": ":half-up"}}}); len(diags) > 0 {
		t.Fatal(diags)
	}
	in, lt := navInput(t, &countingWriter{}, true)
	lt.tr.command = in.execCommand
	in.consume([]byte("3J"))
	got := countedPosition(in)
	in, _ = navInput(t, &countingWriter{}, true)
	in.consume([]byte("uuu"))
	if want := countedPosition(in); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestACountedScrollReadsOnThroughHistoryNotYetHeld(t *testing.T) {
	turns := jumpTurns(1, 40)
	whole, _ := deepJumpFixture(t, turns, 40)
	short, wire := deepJumpFixture(t, turns, 4)
	for _, tr := range []*transcript{whole, short} {
		pressKeys(tr, "150k")
	}
	serve(t, short, wire)
	at := func(tr *transcript) string {
		tr.settle()
		return tr.lineAt(tr.offset) + " " + tr.lineAt(tr.offset+1)
	}
	if got, want := at(short), at(whole); got != want || short.owed != 0 {
		t.Fatalf("landed on %q, want %q (owed %d)", got, want, short.owed)
	}
	pressKeys(short, "gg999k")
	serve(t, short, wire)
	if short.offset != 0 || short.owed != 0 {
		t.Fatalf("at the top: offset %d, owed %d", short.offset, short.owed)
	}
}

func TestAnyKeyStopsACountThatIsStillReading(t *testing.T) {
	tr, wire := deepJumpFixture(t, jumpTurns(1, 40), 2)
	tr.keyCount = 30
	tr.repeat(func() { tr.jumpTurn(-1) })
	if tr.jump == nil || tr.again == nil {
		t.Fatal("fixture: the count did not have to read")
	}
	tr.key('s')
	serve(t, tr, wire)
	if turn := tr.selection.focus.turn; turn < 37 {
		t.Fatalf("the count went on to turn %d after another key", turn)
	}
}

func BenchmarkTheLargestCount(b *testing.B) {
	for _, keys := range []string{"999k", "999\x10"} {
		b.Run(fmt.Sprintf("%q", keys), func(b *testing.B) {
			tr, _ := deepJumpFixture(b, jumpTurns(1, 400), 400)
			for b.Loop() {
				pressKeys(tr, "G"+keys)
			}
		})
	}
}
