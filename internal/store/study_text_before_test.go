package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/provider"
)

// The reminders of old turns, rendered from the converted rows, say what
// 0.104.13 said from the librettos. The expected text comes from 0.104.13's
// rule (patchesBefore): every patch of the window, collapsed to the net diff from 32
// on when that is smaller.

type changesOf []studiedChange

type studiedTurn struct {
	byTheModel changesOf
	changes    changesOf
	marks      int  // patches that move the form's checkpoint marks alone
	ends       bool // the study was dropped before this turn, and begun again
}

type studyTexts struct {
	backend *XwalBackend
	aria    string
	source  string
	got     []string
	want    []string
}

type boundView struct {
	b    *XwalBackend
	aria string
}

func (v boundView) PatchesBetween(after, upTo uint64) ([]message.Patch, error) {
	vps, err := v.b.FormPatchesBetween(v.aria, after, upTo)
	if err != nil {
		return nil, err
	}
	var out []message.Patch
	for _, vp := range vps {
		out = append(out, vp.Patch)
	}
	return out, nil
}

func (v boundView) WalkStudies(after uint64) provider.StudyWalk {
	return v.b.WalkStudyRows(v.aria, after)
}

var studyVersion = regexp.MustCompile(`"version":\d+`)

func said(texts []string) string {
	return studyVersion.ReplaceAllString(strings.Join(texts, "\n"), `"version":N`)
}

// withoutBookkeeping is 0.104.13's own (internal/figaro/agent.go at 7411e7b51),
// letter by letter: it rebuilds a patch on an empty form.
func withoutBookkeeping(p message.Patch) message.Patch {
	hiddenKey := func(k string) bool {
		return strings.HasPrefix(k, "system.libretto.") && k != form.KeyLibrettoAlive
	}
	keep := map[string]json.RawMessage{}
	hidden := false
	for _, ent := range p.Entries() {
		k, raw := ent.Key, ent.New
		if ent.IsRemoval() {
			continue
		}
		if hiddenKey(k) {
			hidden = true
			continue
		}
		keep[k] = raw
	}
	var drops []string
	for _, ent := range p.Entries() {
		if !ent.IsRemoval() {
			continue
		}
		k := ent.Key
		if hiddenKey(k) {
			hidden = true
			continue
		}
		drops = append(drops, k)
	}
	if !hidden {
		return p
	}
	return form.Build(form.Snapshot{}, keep, drops)
}

func collapseBefore(from form.Snapshot, ps []message.Patch) []message.Patch {
	if len(ps) < 32 {
		return ps
	}
	net := form.Fold(from, ps).Diff(from)
	if net.IsIdentity() {
		return nil
	}
	together := 0
	for _, p := range ps {
		together += p.ApproxBytes()
	}
	if net.ApproxBytes() >= together {
		return ps
	}
	return []message.Patch{net}
}

func patchesBefore(t *testing.T, lib *Form, after, upTo uint64) []message.Patch {
	t.Helper()
	vps, err := lib.PatchesBetween(after, upTo)
	if err != nil {
		t.Fatal(err)
	}
	var ps []message.Patch
	from := form.Snapshot{}
	if after > 0 {
		if from, err = lib.StateAt(after); err != nil {
			t.Fatal(err)
		}
	}
	for _, vp := range vps {
		if p := withoutBookkeeping(vp.Patch); !p.IsIdentity() {
			ps = append(ps, p)
		}
	}
	return collapseBefore(from, ps)
}

func stampRole(t *testing.T, b *XwalBackend, aria string, role message.Role, cursors map[string]uint64) {
	t.Helper()
	msg := message.Message{Role: role}
	if role == message.RoleInput {
		msg.Content = []message.Content{message.TextContent("go on")}
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := b.store.trunks.AppendCursors(aria, payload, nil, cursors); err != nil {
		t.Fatal(err)
	}
}

func stampMark(t *testing.T, b *XwalBackend, aria, form string, began bool) {
	t.Helper()
	payload, err := json.Marshal(message.Message{Role: message.RoleInput, Study: &message.StudyMark{FormID: form, Began: began}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := b.store.trunks.AppendCursors(aria, payload, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func moveACheckpointMark(t *testing.T, b *XwalBackend, source string, n int) uint64 {
	t.Helper()
	lib, err := OpenForm(&stumpFormLog{store: b.store, stump: legacyLibrettoPrefix + trimSigil(source)})
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	shown, at := lib.Snapshot()
	key := fmt.Sprintf("%s.%d.pin", KeyCheckpointMarks, 64*(n+1))
	if _, _, err := lib.ApplyEffectPrivileged(form.Build(shown, map[string]json.RawMessage{key: json.RawMessage(asJSON(at))}, nil), 0); err != nil {
		t.Fatal(err)
	}
	v, _ := librettoState(t, b, source)
	return v
}

func textsOfConverted(t *testing.T, born map[string]json.RawMessage, listed []string, turns []studiedTurn) studyTexts {
	t.Helper()
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	aria := newWatchers(t, b, 1)[0]
	src, _, err := b.CreateForm("", form.Build(form.Snapshot{}, born, nil))
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyLibretto(t, b, src)
	if listed != nil {
		snap, err := b.FormState(aria)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]json.RawMessage{form.StudyKeysKey + "." + src: json.RawMessage(asJSON(listed))}
		if _, err := b.ApplyFormPrivileged(aria, form.Build(snap, held, nil)); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(at uint64, cs changesOf) uint64 {
		for _, c := range cs {
			at = mirrorIntoLibretto(t, b, src, c.set, c.drops)
		}
		return at
	}
	cursor := func(v uint64) map[string]uint64 { return map[string]uint64{legacyCursorPrefix + src: v} }
	at, _ := librettoState(t, b, src)
	stampRole(t, b, aria, message.RoleInput, cursor(at))
	told := [][2]uint64{{0, at}}
	for _, turn := range turns {
		from := at
		if turn.ends {
			stampMark(t, b, aria, src, false)
			from = 0
		}
		for i := range turn.marks {
			at = moveACheckpointMark(t, b, src, i)
		}
		if len(turn.byTheModel) > 0 {
			at = apply(at, turn.byTheModel)
			stampRole(t, b, aria, message.RoleOutput, cursor(at))
		}
		at = apply(at, turn.changes)
		stampRole(t, b, aria, message.RoleInput, cursor(at))
		told = append(told, [2]uint64{from, at})
	}

	bound, err := b.FormState(aria)
	if err != nil {
		t.Fatal(err)
	}
	lib, ok := b.legacyHusk(src)
	if !ok {
		t.Fatal("the fixture has no libretto")
	}
	out := studyTexts{aria: aria, source: src}
	for _, window := range told {
		out.want = append(out.want, said(provider.StudyReminderTexts(message.Message{
			Role:         message.RoleInput,
			StudyPatches: map[string][]message.Patch{src: patchesBefore(t, lib, window[0], window[1])},
			StudyAt:      map[string]uint64{src: window[1]},
		}, bound)))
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
	if out.backend, err = NewXwalBackend(dir, legacySegment); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { out.backend.Close() })
	out.got = out.render(t)
	return out
}

func (s studyTexts) render(t *testing.T) []string {
	t.Helper()
	log, err := s.backend.OpenFigIR(s.aria)
	if err != nil {
		t.Fatal(err)
	}
	bound := boundView{b: s.backend, aria: s.aria}
	d := provider.NewDeriver(bound, nil)
	var out []string
	for _, e := range log.Read() {
		msg, snap, ok := d.Next(e)
		if !ok {
			continue
		}
		msg.Patches = nil
		if e.Payload.Role == message.RoleInput && len(e.StudyVersions) > 0 {
			state, err := s.backend.FormState(s.aria)
			if err != nil {
				t.Fatal(err)
			}
			snap = state
			out = append(out, said(provider.StudyReminderTexts(msg, snap)))
		}
		d.Commit(e, msg)
	}
	return out
}

func (s studyTexts) requireAsBefore(t *testing.T) {
	t.Helper()
	if len(s.got) != len(s.want) {
		t.Fatalf("%d turns rendered, want %d", len(s.got), len(s.want))
	}
	for i := range s.want {
		if s.got[i] != s.want[i] {
			t.Errorf("turn %d:\n got %s\nwant %s", i, cutText(s.got[i]), cutText(s.want[i]))
		}
	}
}

func (s studyTexts) requireTold(t *testing.T, turn int, body string) {
	t.Helper()
	if want := provider.Reminder("study:"+s.source, body); s.got[turn] != want {
		t.Errorf("turn %d:\n got %s\nwant %s", turn, cutText(s.got[turn]), cutText(want))
	}
}

func (s studyTexts) requireText(t *testing.T, turn int, body string) {
	t.Helper()
	want := ""
	if body != "" {
		want = provider.Reminder("study:"+s.source, body)
	}
	if s.want[turn] != want {
		t.Errorf("turn %d: 0.104.13's rule gives %s, the row expects %s", turn, cutText(s.want[turn]), cutText(want))
	}
	if s.got[turn] != want {
		t.Errorf("turn %d:\n got %s\nwant %s", turn, cutText(s.got[turn]), cutText(want))
	}
}

func cutText(s string) string {
	if len(s) > 1200 {
		return s[:600] + " … " + s[len(s)-600:]
	}
	return s
}

func setTo(kv ...string) studiedChange {
	c := studiedChange{set: map[string]json.RawMessage{}}
	for i := 0; i < len(kv); i += 2 {
		c.set[kv[i]] = text(kv[i+1])
	}
	return c
}

func dropping(keys ...string) studiedChange { return studiedChange{drops: keys} }

func steps(key string, n int) changesOf {
	var cs changesOf
	for i := range n {
		cs = append(cs, setTo(key, fmt.Sprintf("%d", i)))
	}
	return cs
}

func TestAnOldReminderSaysHowManyChangesItsWindowHeld(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{changes: changesOf{setTo("goal", "b"), setTo("note", "n")}},
		{changes: changesOf{setTo("goal", "c"), setTo("goal", "d"), setTo("goal", "e")}},
		{byTheModel: changesOf{setTo("goal", "f"), setTo("note", "o")}, changes: changesOf{setTo("goal", "g")}},
		{changes: steps("goal", 31)},
		{changes: steps("goal", 40)},
		{byTheModel: steps("note", 20), changes: steps("goal", 20)},
	})
	got.requireAsBefore(t)
	got.requireText(t, 1, `{"changes":2,"set":{"goal":"b","note":"n"},"version":N}`)
	got.requireText(t, 2, `{"changes":3,"set":{"goal":"e"},"version":N}`)
	got.requireText(t, 3, `{"changes":3,"set":{"goal":"g","note":"o"},"version":N}`)
	got.requireText(t, 4, `{"changes":31,"set":{"goal":"30"},"version":N}`)
	got.requireText(t, 5, `{"changes":1,"set":{"goal":"39"},"version":N}`)
}

// 0.104.13 took the libretto's own keys out of a patch and nothing else: a
// patch that moves the form's checkpoint marks counted, towards the 32 too.
func TestPatchesThatMoveCheckpointMarksCount(t *testing.T) {
	added := append(changesOf{setTo("draft", "d")}, steps("goal", 29)...)
	added = append(added, dropping("draft"))
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{marks: 2, changes: steps("goal", 12)},
		{marks: 1, changes: added},
	})
	got.requireAsBefore(t)
	got.requireText(t, 1, `{"changes":14,"set":{"goal":"11"},"version":N}`)
	got.requireText(t, 2, `{"changes":1,"set":{"goal":"28"},"version":N}`)
}

// A study dropped and begun again starts whole, also where the form did not
// move in between: then its first record had no row at all. A converted first
// row is the state, so a key that went meanwhile is known to be gone only if
// nothing of the first study is read under it.
func TestAStudyBegunAgainStartsWhole(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a"), "note": text("n")}, nil, []studiedTurn{
		{changes: changesOf{setTo("goal", "b")}},
		{ends: true},
		{ends: true, changes: changesOf{setTo("goal", "c"), dropping("note")}},
		{changes: changesOf{setTo("goal", "d")}},
	})
	got.requireTold(t, 2, `{"changes":2,"set":{"goal":"b","note":"n"},"version":N}`)
	got.requireTold(t, 3, `{"changes":4,"set":{"goal":"c"},"version":N}`)
	got.requireTold(t, 4, `{"changes":1,"set":{"goal":"d"},"version":N}`)
	if len(got.got) != 5 {
		t.Errorf("%d turns told", len(got.got))
	}
}

func TestManyChangesThatDoNotShrinkKeepTheirNumber(t *testing.T) {
	var fresh changesOf
	for i := range 40 {
		fresh = append(fresh, setTo(fmt.Sprintf("k%02d", i), "v"))
	}
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{{changes: fresh}})
	got.requireAsBefore(t)
}

func TestOlderValuesDoNotWeighInTheCollapse(t *testing.T) {
	born := map[string]json.RawMessage{}
	var changes changesOf
	for i := range 30 {
		born[fmt.Sprintf("k%02d", i)] = text("a")
		changes = append(changes, setTo(fmt.Sprintf("k%02d", i), "b"))
	}
	for i := range 10 {
		changes = append(changes, setTo(fmt.Sprintf("k%02d", i), "c"))
	}
	got := textsOfConverted(t, born, nil, []studiedTurn{{changes: changes}})
	got.requireAsBefore(t)
	if !strings.Contains(got.want[1], `"changes":40,`) {
		t.Fatalf("0.104.13's rule collapsed the window, the row proves nothing: %s", cutText(got.want[1]))
	}
}

func TestAListedStudyCountsOnlyWhatItShows(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a"), "private": text("p")}, []string{"goal"}, []studiedTurn{
		{changes: changesOf{setTo("goal", "b"), setTo("private", "q"), setTo("goal", "c")}},
		{changes: changesOf{setTo("private", "r")}},
	})
	got.requireAsBefore(t)
	got.requireText(t, 1, `{"changes":2,"set":{"goal":"c"},"version":N}`)
	got.requireText(t, 2, "")
}

func TestAFirstWindowCountsFromTheLibrettosBirth(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, nil)
	got.requireAsBefore(t)
	got.requireText(t, 0, `{"changes":1,"set":{"goal":"a"},"version":N}`)
}

func TestAKeyThatComesBackIsTold(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a"), "note": text("n")}, nil, []studiedTurn{
		{changes: changesOf{setTo("goal", "b"), setTo("goal", "a")}},
		{changes: changesOf{setTo("goal", "b"), setTo("note", "m"), setTo("goal", "a")}},
		{byTheModel: changesOf{setTo("goal", "b")}, changes: changesOf{setTo("goal", "a")}},
		{changes: changesOf{dropping("goal"), setTo("goal", "a")}},
		{changes: append(steps("goal", 33), setTo("goal", "a"), setTo("note", "z"))},
		{changes: append(steps("goal", 33), setTo("goal", "a"))},
	})
	got.requireAsBefore(t)
	got.requireText(t, 1, `{"changes":2,"set":{"goal":"a"},"version":N}`)
	got.requireText(t, 2, `{"changes":3,"set":{"goal":"a","note":"m"},"version":N}`)
	got.requireText(t, 3, `{"changes":2,"set":{"goal":"a"},"version":N}`)
	got.requireText(t, 5, `{"changes":1,"set":{"note":"z"},"version":N}`)
	got.requireText(t, 6, "")
}

func TestAKeySetAndRemovedInOneWindowIsTold(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{changes: changesOf{setTo("brief", "x"), dropping("brief")}},
		{byTheModel: changesOf{setTo("brief", "x")}, changes: changesOf{dropping("brief")}},
		{changes: append(append(steps("goal", 33), setTo("brief", "x")), dropping("brief"))},
	})
	got.requireAsBefore(t)
	got.requireText(t, 1, `{"changes":2,"removed":["brief"],"version":N}`)
	got.requireText(t, 2, `{"changes":2,"removed":["brief"],"version":N}`)
}

func TestAnOldReminderShowsEveryKeyItsLimitLeftRoomFor(t *testing.T) {
	big := strings.Repeat("x", 7000)
	wide := studiedChange{set: map[string]json.RawMessage{}}
	for i := range 90 {
		wide.set[fmt.Sprintf("wide.k%03d", i)] = text(strings.Repeat("w", 150))
	}
	got := textsOfConverted(t, map[string]json.RawMessage{"a": text(big), "z": text("1")}, nil, []studiedTurn{
		{changes: changesOf{setTo("a", big+"y", "z", "2")}},
		{changes: changesOf{setTo("a", "small", "z", "3")}},
		{changes: changesOf{setTo("a", big, "b", big, "c", big, "d", big, "e", big, "z", "4")}},
		{changes: changesOf{wide, setTo("z", "5")}},
		{changes: changesOf{dropping("wide", "a", "b"), setTo("z", "6")}},
	})
	got.requireAsBefore(t)
	if !strings.Contains(got.got[4], "keys not shown") {
		t.Fatalf("the wide window was not cut, the row proves nothing: %s", cutText(got.got[4]))
	}
}

func TestAWindowOfSeveralRowsIsCutOnceAsAWhole(t *testing.T) {
	wide := func(mark string) studiedChange {
		c := studiedChange{set: map[string]json.RawMessage{}}
		for i := range 90 {
			c.set[fmt.Sprintf("k%03d", i)] = text(strings.Repeat(mark, 150))
		}
		return c
	}
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{byTheModel: changesOf{wide("u")}, changes: changesOf{wide("v")}},
	})
	got.requireAsBefore(t)
	got = textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{byTheModel: changesOf{wide("u")}, changes: changesOf{setTo("k089", "told")}},
	})
	got.requireAsBefore(t)
	shown := got.got[1]
	if !strings.Contains(shown, `"k089":"told"`) || !strings.Contains(shown, "36 keys not shown") {
		t.Fatalf("a key told later is counted as hidden: %s", cutText(shown))
	}
}

func TestAnOlderValueIsNotToldForAKeyTheLimitLeftOut(t *testing.T) {
	wide := studiedChange{set: map[string]json.RawMessage{"z": text(strings.Repeat("z", 150))}}
	for i := range 60 {
		wide.set[fmt.Sprintf("k%03d", i)] = text(strings.Repeat("w", 150))
	}
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{byTheModel: changesOf{setTo("z", "early")}, changes: changesOf{wide}},
	})
	got.requireAsBefore(t)
	if strings.Contains(got.got[1], "early") {
		t.Fatalf("an older value is told as the last: %s", cutText(got.got[1]))
	}
}

func TestABranchRemovedAndSetAgainIsToldBack(t *testing.T) {
	born := map[string]json.RawMessage{"queue.x.state": text("open"), "queue.x.note": text("n"), "queue.keep": text("k")}
	again := changesOf{dropping("queue.x"), setTo("queue.x.state", "new")}
	got := textsOfConverted(t, born, nil, []studiedTurn{
		{changes: again},
		{byTheModel: again[:1], changes: again[1:]},
		{changes: changesOf{setTo("queue.x.state", "late"), dropping("queue.x")}},
		{byTheModel: changesOf{setTo("queue.x.state", "late")}, changes: changesOf{dropping("queue.x")}},
		{changes: changesOf{setTo("queue.x.state", "s"), dropping("queue.x"), setTo("queue.x.note", "m")}},
		{changes: changesOf{setTo("queue.x.note", "p"), setTo("queue.x", "flat")}},
		{byTheModel: changesOf{setTo("queue.y.a", "1")}, changes: changesOf{setTo("queue.y", "flat")}},
		{changes: changesOf{dropping("queue.y")}},
	})
	got.requireText(t, 8, `{"changes":1,"removed":["queue.y"],"version":N}`)
	got.requireText(t, 1, `{"changes":2,"removed":["queue.x"],"set":{"queue.x.state":"new"},"version":N}`)
	got.requireText(t, 2, `{"changes":2,"removed":["queue.x"],"set":{"queue.x.state":"new"},"version":N}`)
	got.requireTold(t, 3, `{"changes":2,"removed":["queue.x"],"version":N}`)
	got.requireTold(t, 4, `{"changes":2,"removed":["queue.x"],"version":N}`)
	got.requireTold(t, 5, `{"changes":3,"removed":["queue.x"],"set":{"queue.x.note":"m"},"version":N}`)
	got.requireTold(t, 6, `{"changes":2,"set":{"queue.x":"flat"},"version":N}`)
	got.requireTold(t, 7, `{"changes":2,"set":{"queue.y":"flat"},"version":N}`)
}

func TestAKeyIsToldUnderTheNameTheChangeGaveIt(t *testing.T) {
	raw := func(key, v string) studiedChange {
		return studiedChange{set: map[string]json.RawMessage{key: json.RawMessage(v)}}
	}
	got := textsOfConverted(t, map[string]json.RawMessage{"note": text("n"), "only.child": text("c"), "deep.note": text("d")}, nil, []studiedTurn{
		{changes: changesOf{raw("plan.a.b", `"v"`), raw("whole", `{"x":1,"y":{"z":2}}`)}},
		{changes: changesOf{raw("note", `{"x":1}`), raw("deep.note", `{"x":{"y":2}}`)}},
		{changes: changesOf{raw("note", `{}`), raw("deep.note", `null`)}},
		{changes: changesOf{dropping("only.child")}},
		{changes: changesOf{raw("plan", `7`)}},
	})
	got.requireAsBefore(t)
	got.requireText(t, 1, `{"changes":2,"set":{"plan.a.b":"v","whole.x":1,"whole.y.z":2},"version":N}`)
	got.requireText(t, 2, `{"changes":2,"set":{"deep.note.x.y":2,"note.x":1},"version":N}`)
	got.requireText(t, 5, `{"changes":1,"set":{"plan":7},"version":N}`)
}

func TestALeafReplacedInsideANewBranchIsNotTold(t *testing.T) {
	raw := func(key, v string) studiedChange {
		return studiedChange{set: map[string]json.RawMessage{key: json.RawMessage(v)}}
	}
	branch := raw("note", `{"x":1,"y":{"z":2}}`)
	got := textsOfConverted(t, map[string]json.RawMessage{"note": text("n")}, nil, []studiedTurn{
		{changes: changesOf{branch, setTo("note.y", "flat")}},
		{changes: changesOf{setTo("note", "n")}},
		{byTheModel: changesOf{branch}, changes: changesOf{dropping("note.y")}},
		{changes: changesOf{setTo("note", "n")}},
		{changes: changesOf{branch, raw("note.x", `{"deep":3}`)}},
	})
	got.requireTold(t, 1, `{"changes":2,"set":{"note.x":1,"note.y":"flat"},"version":N}`)
	got.requireTold(t, 3, `{"changes":2,"removed":["note.y"],"set":{"note.x":1},"version":N}`)
	got.requireTold(t, 5, `{"changes":2,"set":{"note.x.deep":3,"note.y.z":2},"version":N}`)
}

// The older value of r is what r held just before its own change. With r.a
// changed ahead of it in the window, that is not what the window began with,
// and a branch that ends at it has changed all the same.
func TestABranchThatEndsAtAValueOfTheSameWindowIsTold(t *testing.T) {
	changes := append(changesOf{setTo("r.a", "v"), setTo("r", "flat")}, steps("goal", 32)...)
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{byTheModel: changes, changes: changesOf{setTo("r.a", "v")}},
		{byTheModel: append(changesOf{setTo("r.a", "w"), setTo("r", "flat")}, steps("goal", 33)...), changes: changesOf{setTo("r.a", "w")}},
	})
	got.requireTold(t, 1, `{"changes":1,"set":{"goal":"31","r":{"a":"v"}},"version":N}`)
	got.requireTold(t, 2, `{"changes":1,"set":{"goal":"32","r":{"a":"w"}},"version":N}`)
}

func leavesOf(s form.Snapshot) map[string]string {
	out := map[string]string{}
	for k, v := range s.All() {
		if string(v) != "{}" {
			out[k] = asJSON(v)
		}
	}
	return out
}

// toldThoughGone reports what 0.104.13 went on telling after a later patch of
// the window had replaced it: a key under a branch set or removed as a whole,
// a plain value a branch took the place of.
func toldThoughGone(ps []message.Patch, listed []string) map[string]bool {
	last := map[string]json.RawMessage{}
	gone := map[string]bool{}
	for _, p := range ps {
		ops := map[string]bool{}
		var shown []form.Entry
		for _, ent := range p.Entries() {
			if form.StudyKeyShown(ent.Key, listed) {
				ops[ent.Key] = true
				shown = append(shown, ent)
			}
		}
		for key, v := range last {
			if livedoc.UnderAny(key, ops) {
				gone[key] = true
			}
			if v == nil || string(v) == "{}" {
				continue
			}
			for _, ent := range shown {
				if !ent.IsRemoval() && strings.HasPrefix(ent.Key, key+".") {
					gone[key] = true
				}
			}
		}
		for _, ent := range shown {
			last[ent.Key] = ent.New
			delete(gone, ent.Key)
		}
	}
	return gone
}

// withoutGone is the window as 0.104.13 would have told it had it left those
// keys out, and the number it told all the same.
func withoutGone(ps []message.Patch, gone map[string]bool, listed []string) (kept []message.Patch, changes int) {
	for _, p := range ps {
		if form.TouchesStudyKeys(p, listed) {
			changes++
		}
		set := map[string]json.RawMessage{}
		var drops []string
		for _, ent := range p.Entries() {
			switch {
			case gone[ent.Key]:
			case ent.IsRemoval():
				drops = append(drops, ent.Key)
			default:
				set[ent.Key] = ent.New
			}
		}
		kept = append(kept, form.Build(form.Snapshot{}, set, drops))
	}
	return kept, changes
}

// hiddenUnderAValue: a study of q.b is told nothing when q turns from a plain
// value into an object that holds b. 0.104.13 told it; named, 0.105.1.
func hiddenUnderAValue(p message.Patch, listed []string) bool {
	for _, ent := range p.Entries() {
		if ent.IsRemoval() || form.StudyKeyShown(ent.Key, listed) {
			continue
		}
		if form.TouchesStudyKeys(form.Build(form.Snapshot{}, map[string]json.RawMessage{ent.Key: ent.New}, nil), listed) {
			return true
		}
	}
	return false
}

func TestARowsTextIsTheEndOfItsWindowAndReadsAsBefore(t *testing.T) {
	const source = "@s"
	keys := []string{"p", "q", "q.a", "q.b", "q.b.c", "q.b.d", "r.s", "r.s.t", "z"}
	values := []json.RawMessage{
		json.RawMessage(`1`), json.RawMessage(`null`), json.RawMessage(`[1,2]`), json.RawMessage(`{"x":1,"y":{"z":2}}`),
		text("s"), text("t"), text(strings.Repeat("é", 1200)), text(strings.Repeat("q", 4000)),
	}
	const draws = 4000
	asBefore, stale, collapsed, silent, leftOut := 0, 0, 0, 0, 0
	var red []string
	fails := 0
	fail := func(format string, args ...any) {
		if fails++; fails <= 3 {
			red = append(red, fmt.Sprintf(format, args...))
		}
	}
	for seed := range int64(draws) {
		r := rand.New(rand.NewSource(seed))
		var listed []string
		if seed%4 == 3 {
			listed = []string{"q.b", "z"}
		}
		start := form.Snapshot{}
		draw := func() message.Patch {
			set := map[string]json.RawMessage{}
			var drops []string
			for range r.Intn(3) + 1 {
				k := keys[r.Intn(len(keys))]
				if r.Intn(3) == 0 && start.Has(k) {
					drops = append(drops, k)
				} else {
					set[k] = values[r.Intn(len(values))]
				}
			}
			next, p := start.ApplyEffective(form.Build(start, set, drops))
			start = next
			return p
		}
		for range 4 {
			draw()
		}
		from := start
		n := r.Intn(7) + 1
		if seed%10 == 0 {
			n = 30 + r.Intn(10)
		}
		records := make([][]VersionedPatch, r.Intn(4)+1)
		var patches []message.Patch
		unseen := false
		for i := range n {
			p := draw()
			at := i * len(records) / n
			records[at] = append(records[at], VersionedPatch{Version: uint64(i + 1), Patch: p})
			if p.IsIdentity() {
				continue
			}
			beside := form.Build(form.Snapshot{}, map[string]json.RawMessage{legacyLibrettoAtKey: json.RawMessage(asJSON(i))}, nil)
			patches = append(patches, withoutBookkeeping(form.Merge(p, beside)))
			unseen = unseen || listed != nil && hiddenUnderAValue(p, listed)
		}
		end := start

		var w studyFold
		rows := 0
		at := from
		for _, ps := range records {
			deltas := map[string]livedoc.FormDelta{}
			before := at
			for _, vp := range ps {
				livedoc.FoldStudy(deltas, source, livedoc.FormStudied, listed, vp.Patch)
				at = at.Apply(vp.Patch)
			}
			told := CountStudyChanges(ps, listed, func() (form.Snapshot, error) { return before, nil })
			raw, err := EncodeStudyRow(deltas, map[string]StudyWindowTold{source: told})
			if err != nil {
				t.Fatal(err)
			}
			row, err := DecodeStudyRow(raw)
			if err != nil {
				t.Fatal(err)
			}
			if told.Patches > 0 {
				rows++
			}
			w.row(row, source)
		}

		if listed == nil {
			ends := w.ends()
			got := from
			said := maps.Clone(ends.Set)
			for _, k := range ends.Removed {
				said[k] = nil
			}
			for _, k := range slices.Sorted(maps.Keys(said)) {
				if said[k] == nil {
					got = got.DeletePath(k)
				} else {
					got = got.SetPath(k, said[k])
				}
			}
			if g, want := leavesOf(got), leavesOf(end); !maps.Equal(g, want) {
				fail("seed %d, %d patches in %d rows: what is told leads to\n %s\nand the form ends at\n %s", seed, n, len(records), cutText(asJSON(g)), cutText(asJSON(want)))
			}
		}

		if len(patches) >= 32 {
			collapsed++
			if rows > 1 {
				leftOut++
				continue
			}
			if !maps.Equal(leavesOf(form.Fold(from, patches)), leavesOf(end)) {
				silent++
				leftOut++
				continue
			}
			patches = collapseBefore(from, patches)
		}
		if unseen {
			leftOut++
			continue
		}
		var number map[string]int
		if gone := toldThoughGone(patches, listed); len(gone) > 0 {
			var changes int
			patches, changes = withoutGone(patches, gone, listed)
			number = map[string]int{source: changes}
			stale++
		}
		bound := form.Snapshot{}
		if listed != nil {
			bound = bound.SetPath(form.StudyKeysKey+"."+source, json.RawMessage(asJSON(listed)))
		}
		said := func(ps []message.Patch, changes map[string]int) string {
			return strings.Join(provider.StudyReminderTexts(message.Message{
				Role: message.RoleInput, StudyPatches: map[string][]message.Patch{source: ps}, StudyChanges: changes,
			}, bound), "\n")
		}
		got, want := said(w.patches(), map[string]int{source: w.count.Changes}), said(patches, number)
		if got != want {
			fail("seed %d, %d patches in %d rows, keys %v:\n got %s\nwant %s", seed, n, len(records), listed, cutText(got), cutText(want))
			continue
		}
		asBefore++
	}
	if fails > 0 {
		t.Errorf("%d checks of %d draws fail, the first three:\n%s", fails, draws, strings.Join(red, "\n"))
	}
	t.Logf("%d draws: as before %d, of these %d but for keys that are gone; windows of 32 and more %d, of these %d where 0.104.13's own fold lost a change; left out %d", draws, asBefore, stale, collapsed, silent, leftOut)
	if leftOut*5 > draws || stale < 200 || collapsed-silent < 50 {
		t.Fatalf("the draw proved little: left out %d of %d, stale %d, collapsed %d, silent %d", leftOut, draws, stale, collapsed, silent)
	}
}

func TestAWindowOfFourThousandKeysIsTold(t *testing.T) {
	wide := studiedChange{set: map[string]json.RawMessage{}}
	for i := range 4000 {
		wide.set[fmt.Sprintf("queue.k%04d.state", i)] = text("open")
	}
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{{changes: changesOf{wide}}})
	got.requireAsBefore(t)
	log, err := got.backend.OpenStudyDeltas(got.aria)
	if err != nil {
		t.Fatal(err)
	}
	rows := log.Read()
	from, to := rows[len(rows)-2].FigaroLT, rows[len(rows)-1].FigaroLT
	start := time.Now()
	ps, _, _, ok := got.backend.StudyWindow(got.aria, from, to, got.source)
	took := time.Since(start)
	if !ok || len(ps) != 4000 {
		t.Fatalf("served %v, %d of 4000 keys", ok, len(ps))
	}
	t.Logf("one window of 4000 keys through StudyWindow: %s", took)
}

func TestARowOfTwoMebibytesIsKeptWholeAndCutOnlyWhereItIsRead(t *testing.T) {
	wide := studiedChange{set: map[string]json.RawMessage{}}
	for i := range 2100 {
		wide.set[fmt.Sprintf("k%04d", i)] = text(strings.Repeat("w", 1000))
	}
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{{changes: changesOf{wide}}})
	got.requireAsBefore(t)
	log, err := got.backend.OpenStudyDeltas(got.aria)
	if err != nil {
		t.Fatal(err)
	}
	tail, ok := log.PeekTail()
	if !ok || len(tail.Payload) != 1 || len(tail.Payload[0]) < 2<<20 {
		t.Fatal("the row is not kept whole")
	}
	row, err := DecodeStudyRow(tail.Payload[0])
	if err != nil {
		t.Fatal(err)
	}
	if n := len(row.Deltas); n != 2100 {
		t.Fatalf("%d of 2100 keys in the row", n)
	}
	shown := row.Shown()
	if line := shown[got.source+livedoc.ElidedSuffix]; line.Count == 0 || line.Count+len(shown)-1 != 2100 {
		t.Fatalf("%d entries shown, %d said to be hidden, of 2100", len(shown)-1, line.Count)
	}
}

func TestOldRemindersReadAsBeforeOverAnyHistory(t *testing.T) {
	keys := []string{"a", "b", "c.d", "c.e", "c.f.g", "list", "name"}
	values := []json.RawMessage{
		json.RawMessage(`1`), json.RawMessage(`null`), json.RawMessage(`[1,2]`), text("s"), text("t"),
		text(strings.Repeat("é", 1500)), text(strings.Repeat("q", 2045)),
	}
	r := rand.New(rand.NewSource(3))
	change := func() studiedChange {
		c := studiedChange{set: map[string]json.RawMessage{}}
		for range r.Intn(3) + 1 {
			k := keys[r.Intn(len(keys))]
			if r.Intn(4) == 0 {
				c.drops = append(c.drops, k)
				delete(c.set, k)
			} else if !slices.Contains(c.drops, k) {
				c.set[k] = values[r.Intn(len(values))]
			}
		}
		return c
	}
	held := 0
	for round := range 6 {
		var listed []string
		if round%3 == 2 {
			listed = []string{"a", "c"}
		}
		var turns []studiedTurn
		for range 25 {
			var turn studiedTurn
			for range r.Intn(8) {
				turn.changes = append(turn.changes, change())
			}
			if r.Intn(3) == 0 {
				turn.byTheModel = changesOf{setTo("a", "m"), setTo("b", fmt.Sprint(r.Intn(3)))}
			}
			turns = append(turns, turn)
		}
		got := textsOfConverted(t, map[string]json.RawMessage{"a": text("born"), "c.d": text("born")}, listed, turns)
		got.requireAsBefore(t)
		for _, w := range got.want {
			if strings.Contains(w, `"changes"`) && !strings.Contains(w, `"changes":1,`) {
				held++
			}
		}
	}
	if held < 50 {
		t.Fatalf("only %d windows held several changes", held)
	}
}

func TestRowsServeAWindowTheModelsRecordClosed(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{byTheModel: changesOf{setTo("goal", "b"), setTo("goal", "c")}},
		{},
	})
	got.requireAsBefore(t)
	got.requireText(t, 1, `{"changes":2,"set":{"goal":"c"},"version":N}`)
	got.requireText(t, 2, "")
	log, err := got.backend.OpenFigIR(got.aria)
	if err != nil {
		t.Fatal(err)
	}
	var inputs []uint64
	for _, e := range log.Read() {
		if e.Payload.Role == message.RoleInput && len(e.StudyVersions) > 0 {
			inputs = append(inputs, e.LT)
		}
	}
	for i := 1; i < len(inputs); i++ {
		if _, _, _, ok := got.backend.StudyWindow(got.aria, inputs[i-1], inputs[i], got.source); !ok {
			t.Errorf("the window up to record %d is not served from the rows", inputs[i])
		}
	}
}

func TestTheRowsOfAFigaroHoldNothingNewForItsReaders(t *testing.T) {
	got := textsOfConverted(t, map[string]json.RawMessage{"goal": text("a")}, nil, []studiedTurn{
		{changes: changesOf{setTo("goal", "b"), setTo("note", "n")}},
	})
	log, err := got.backend.OpenStudyDeltas(got.aria)
	if err != nil {
		t.Fatal(err)
	}
	carried := 0
	for _, row := range log.Read() {
		var ds map[string]map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload[0], &ds); err != nil {
			t.Fatal(err)
		}
		for _, path := range slices.Sorted(maps.Keys(ds)) {
			if !strings.HasPrefix(path, got.source+".") {
				t.Errorf("a row names %s, which is no change of the form", path)
			}
			if ds[path]["window"] != nil {
				carried++
			}
		}
	}
	if carried != 2 {
		t.Errorf("%d entries carry a window's number, want one a row", carried)
	}
}
