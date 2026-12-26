package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
)

func shownEntries(p form.Patch) []form.Entry {
	var out []form.Entry
	for _, e := range p.Entries() {
		if !studyBookkeeping(e.Key) {
			out = append(out, e)
		}
	}
	return out
}

func sameEntry(a, b form.Entry) bool {
	return a.Key == b.Key &&
		(a.Old == nil) == (b.Old == nil) && bytes.Equal(a.Old, b.Old) &&
		(a.New == nil) == (b.New == nil) && bytes.Equal(a.New, b.New)
}

func olderLost(got, want []form.Entry) int {
	held := map[string]json.RawMessage{}
	for _, e := range got {
		held[e.Key] = e.Old
	}
	n := 0
	for _, e := range want {
		if e.Old != nil && !bytes.Equal(held[e.Key], e.Old) {
			n++
		}
	}
	return n
}

func TestAStudyPatchKeepsEveryEntryItShows(t *testing.T) {
	keys := []string{
		"a", "b", "queue", "queue.x", "queue.y.z", "target-aria", "list",
		"system", "system.libretto", "system.libretto.at", "system.libretto.refs",
		"runtime", "runtime.other", KeyCheckpointMarks, KeyCheckpointMarks + ".m",
	}
	values := []string{
		`1`, `2`, `"s"`, `null`, `true`, `[1,2]`, `[]`, `{}`, `{"p":1}`, `{"p":{"q":null},"r":[3]}`,
		`{"libretto":{"at":4,"note":"n"}}`, `{"at":5,"refs":[]}`, `{"checkpoint":{"marks":{"k":1}},"kept":2}`,
	}
	r := rand.New(rand.NewSource(1))
	snap := form.Snapshot{}
	var olds, pruned, lost int
	var wrong string
	for i := 0; i < 20000; i++ {
		set := map[string]json.RawMessage{}
		var drops []string
		for n := r.Intn(4) + 1; n > 0; n-- {
			k := keys[r.Intn(len(keys))]
			if r.Intn(4) == 0 {
				drops = append(drops, k)
				continue
			}
			set[k] = json.RawMessage(values[r.Intn(len(values))])
		}
		p := form.Build(snap, set, drops)
		snap = snap.Apply(p)
		want := shownEntries(p)
		cut := studyPatch(p)
		got := cut.Entries()
		missing := olderLost(got, want)
		lost += missing
		if wrong == "" && missing == 0 && (len(want) == 0 && !cut.IsIdentity() || !slices.EqualFunc(got, want, sameEntry)) {
			wrong = fmt.Sprintf("patch %d (set %s, drop %v), identity %v:\n got %s\nwant %s", i, asJSON(set), drops, cut.IsIdentity(), asJSON(got), asJSON(want))
		}
		if len(want) != len(p.Entries()) {
			pruned++
			for _, e := range want {
				if e.Old != nil {
					olds++
				}
			}
		}
	}
	if lost > 0 {
		t.Errorf("older values lost beside bookkeeping: %d", lost)
	}
	if wrong != "" {
		t.Error(wrong)
	}
	if pruned < 1000 || olds < 1000 {
		t.Fatalf("the stream proved little: %d patches with bookkeeping, %d older values beside it", pruned, olds)
	}
}

func TestAStudyPatchOfADeletionSaysTheFormIsGone(t *testing.T) {
	held := form.Snapshot{}.SetPath("queue.a", json.RawMessage(`1`))
	p := form.Build(held, map[string]json.RawMessage{TombstoneKey: json.RawMessage(`"deleted"`), "queue.a": json.RawMessage(`2`)}, nil)
	want := []form.Entry{
		{Key: "queue.a", Old: json.RawMessage(`1`), New: json.RawMessage(`2`)},
		{Key: form.KeyLibrettoAlive, New: json.RawMessage(`false`)},
	}
	if got := studyPatch(p).Entries(); !slices.EqualFunc(got, want, sameEntry) {
		t.Fatalf("got %s\nwant %s", asJSON(got), asJSON(want))
	}
}

func asJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

func mirrorIntoLibretto(t *testing.T, b *XwalBackend, source string, set map[string]json.RawMessage, drops []string) uint64 {
	t.Helper()
	src, err := b.form(source)
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := src.Snapshot()
	at, err := b.ApplyForm(source, form.Build(snap, set, drops))
	if err != nil {
		t.Fatal(err)
	}
	lib, err := OpenForm(&stumpFormLog{store: b.store, stump: legacyLibrettoPrefix + trimSigil(source)})
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	shown, _ := lib.Snapshot()
	mirrored := map[string]json.RawMessage{legacyLibrettoAtKey: json.RawMessage(asJSON(at))}
	for k, v := range set {
		mirrored[k] = v
	}
	if _, _, err := lib.ApplyEffectPrivileged(form.Build(shown, mirrored, drops), 0); err != nil {
		t.Fatal(err)
	}
	v, _ := librettoState(t, b, source)
	return v
}

type studiedChange struct {
	set   map[string]json.RawMessage
	drops []string
}

type studiedSource struct {
	born    map[string]json.RawMessage
	listed  []string
	windows []studiedChange
}

func text(s string) json.RawMessage { return json.RawMessage(asJSON(s)) }

func convertStudies(t *testing.T, studied ...studiedSource) (got, want []string, olds int) {
	t.Helper()
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	aria := newWatchers(t, b, 1)[0]
	var sources []string
	keys := map[string][]string{}
	for _, s := range studied {
		id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, s.born, nil))
		if err != nil {
			t.Fatal(err)
		}
		writeLegacyLibretto(t, b, id)
		sources = append(sources, id)
		if s.listed == nil {
			continue
		}
		keys[id] = s.listed
		snap, err := b.FormState(aria)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]json.RawMessage{form.StudyKeysKey + "." + id: json.RawMessage(asJSON(s.listed))}
		if _, err := b.ApplyFormPrivileged(aria, form.Build(snap, held, nil)); err != nil {
			t.Fatal(err)
		}
	}
	versions := []map[string]uint64{{}}
	stamp := func() {
		cursors := map[string]uint64{}
		for _, src := range sources {
			cursors[legacyCursorPrefix+src] = versions[len(versions)-1][src]
		}
		stampLegacy(t, b, aria, cursors)
	}
	for _, src := range sources {
		versions[0][src], _ = librettoState(t, b, src)
	}
	stamp()
	for w := range studied[0].windows {
		at := map[string]uint64{}
		for i, src := range sources {
			at[src] = mirrorIntoLibretto(t, b, src, studied[i].windows[w].set, studied[i].windows[w].drops)
		}
		versions = append(versions, at)
		stamp()
	}

	bound, err := b.FormState(aria)
	if err != nil {
		t.Fatal(err)
	}
	want = make([]string, len(versions))
	for i := 1; i < len(versions); i++ {
		deltas := map[string]livedoc.FormDelta{}
		for _, src := range sources {
			lib, ok := b.legacyHusk(src)
			if !ok {
				t.Fatalf("no libretto of %s", src)
			}
			ps, err := lib.PatchesBetween(versions[i-1][src], versions[i][src])
			if err != nil {
				t.Fatal(err)
			}
			kind := livedoc.FormStudied
			if lib.Read().Snapshot.Has("target-aria") {
				kind = livedoc.FormRole
			}
			for _, vp := range ps {
				livedoc.FoldStudy(deltas, src, kind, keys[src], vp.Patch)
			}
			delete(deltas, src+"."+legacyLibrettoAtKey)
		}
		for _, d := range deltas {
			if d.Prev != nil {
				olds++
			}
		}
		want[i] = asJSON(livedoc.BoundStudyDeltas(deltas, form.ReadDeltaLimits(bound)))
	}
	b.closeLegacyReaders()

	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.LibrettosOut, f.Inherited, f.StoreVersion = false, false, runtimeNamesGeneration
	f.Applied = []string{quotaMirrorName, "grants-moved"}
	if err := writeSchema(dir, f); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err = NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })

	log, err := b.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	rows := log.Read()
	if len(rows) != len(versions) {
		t.Fatalf("the conversion wrote %d study rows for %d stamped records", len(rows), len(versions))
	}
	got = make([]string, len(rows))
	for i, row := range rows {
		var shown map[string]livedoc.FormDelta
		if err := json.Unmarshal(row.Payload[0], &shown); err != nil {
			t.Fatal(err)
		}
		got[i] = asJSON(shown)
	}
	return got, want, olds
}

func requireRows(t *testing.T, got, want []string) {
	t.Helper()
	for i := 1; i < len(got); i++ {
		if got[i] != want[i] {
			t.Errorf("row %d:\n got %s\nwant %s", i, got[i], want[i])
		}
	}
}

func TestTheConversionKeepsEveryOlderValueOfAStudy(t *testing.T) {
	got, want, olds := convertStudies(t,
		studiedSource{
			born: map[string]json.RawMessage{"goal": text("a"), "gone": text("x"), "void": text("y"), "deep.er": text("1")},
			windows: []studiedChange{
				{set: map[string]json.RawMessage{"goal": text("b"), "fresh": json.RawMessage(`1`)}},
				{set: map[string]json.RawMessage{"deep.er": text("2")}, drops: []string{"gone"}},
				{set: map[string]json.RawMessage{"void": json.RawMessage(`null`), "goal": text("c")}},
			},
		},
		studiedSource{
			born: map[string]json.RawMessage{"target-aria": text("one"), "name": text("seat")},
			windows: []studiedChange{
				{set: map[string]json.RawMessage{"target-aria": text("two")}},
				{set: map[string]json.RawMessage{"name": text("chair")}},
				{set: map[string]json.RawMessage{"target-aria": text("three")}},
			},
		},
	)
	if olds < 8 {
		t.Fatalf("the librettos themselves show %d older values", olds)
	}
	requireRows(t, got, want)
}
