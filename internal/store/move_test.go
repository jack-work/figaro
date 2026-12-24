package store

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
)

func moveBackend(t *testing.T) *XwalBackend {
	t.Helper()
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	return be
}

func shipOutbound(t *testing.T, out *Outbound, g *xwal.Graft) {
	t.Helper()
	for _, f := range out.Files {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Write(f.Node, f.Channel, f.Name, 0, data); err != nil {
			t.Fatal(err)
		}
	}
}

type ariaView struct {
	IR          []message.Message
	Translation [][]json.RawMessage
	Form        string
	Meta        *AriaMeta
	Parent      string
}

func viewAria(t *testing.T, be *XwalBackend, id string) ariaView {
	t.Helper()
	ir, err := be.OpenFigIR(id)
	if err != nil {
		t.Fatalf("open %s: %v", id, err)
	}
	tr, err := be.OpenTranslator(id, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	var v ariaView
	v.IR = readAll(ir)
	for _, e := range tr.ReadFrom(1, 0) {
		v.Translation = append(v.Translation, e.Payload)
	}
	snap, err := be.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	v.Form = string(raw)
	if v.Meta, err = be.Meta(id); err != nil {
		t.Fatal(err)
	}
	n, _ := be.Node(id)
	v.Parent = n.Parent
	return v
}

func talk(t *testing.T, be *XwalBackend, id string, turn uint64, text string) uint64 {
	t.Helper()
	ir, err := be.OpenFigIR(id)
	if err != nil {
		t.Fatal(err)
	}
	put(t, ir, ask(turn, text))
	lt := put(t, ir, answer(turn, text+"!"))
	tr, err := be.OpenTranslator(id, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Append(arialog.Entry[[]json.RawMessage]{LT: lt, Payload: []json.RawMessage{json.RawMessage(`{"signed":"` + text + `"}`)}}); err != nil {
		t.Fatal(err)
	}
	return lt
}

// A whole fork component moves between backends under its ids: the IR, the
// translator cache, the bound form and the meta sidecar read back the same on the
// new home, the old home forgets it, and a neighbour under the same outfit
// is untouched.
func TestABackendMovesAComponentWhole(t *testing.T) {
	src, dst := moveBackend(t), moveBackend(t)
	outfit, err := src.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{"credo": json.RawMessage(`"figaro"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	a, err := src.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	neighbour, err := src.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	talk(t, src, neighbour, 1, "hello")
	at := talk(t, src, a, 1, "alpha")
	talk(t, src, a, 2, "beta")
	if _, err := src.ApplyForm(a, form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"moving"`)}, nil)); err != nil {
		t.Fatal(err)
	}
	if err := src.UpdateMeta(a, func(m *AriaMeta) { m.Mantra = "moving"; m.TTLMS = 3600000; m.CreatedAtMS = 1 }); err != nil {
		t.Fatal(err)
	}
	b, _, err := src.ForkWith(a, at, birth("b"))
	if err != nil {
		t.Fatal(err)
	}
	talk(t, src, b, 2, "gamma")

	before := map[string]ariaView{a: viewAria(t, src, a), b: viewAria(t, src, b)}
	neighbourBefore := viewAria(t, src, neighbour)

	out, err := src.ExportComponent(b, "feedf00d")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if got := out.TrunkIDs(); !reflect.DeepEqual(got, []string{a, b}) {
		t.Fatalf("component %v, want [%s %s]", got, a, b)
	}
	digest, err := out.Digest()
	if err != nil {
		t.Fatal(err)
	}
	g, err := dst.BeginImport("feedf00d", out.Component)
	if err != nil {
		t.Fatal(err)
	}
	shipOutbound(t, out, g)
	if err := dst.CommitImport(g, digest, out.Metas); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a, b} {
		got := viewAria(t, dst, id)
		want := before[id]
		if id == a {
			got.Parent, want.Parent = "", ""
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s on the new home:\n%+v\nwant\n%+v", id, got, want)
		}
	}
	if entries := dst.TTLEntries(); len(entries) != 1 || entries[0].ID != a {
		t.Fatalf("ttl on the new home: %+v", entries)
	}

	if err := src.RemoveMoved(out.Component, "feedf00d", src.StudiersOfEach(out.Component.TrunkIDs())); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a, b} {
		if _, ok := src.Node(id); ok {
			t.Fatalf("%s still listed on the old home", id)
		}
		if m, _ := src.Meta(id); m != nil {
			t.Fatalf("%s meta left on the old home", id)
		}
	}
	if got := viewAria(t, src, neighbour); !reflect.DeepEqual(got, neighbourBefore) {
		t.Fatal("the neighbour under the same outfit changed")
	}
	talk(t, dst, b, 3, "delta")
}

func TestAStudyLandingWhileAFormMovesAwayIsRefused(t *testing.T) {
	src, dst := moveBackend(t), moveBackend(t)
	outfit, err := src.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{"credo": json.RawMessage(`"figaro"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	a, err := src.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	w, err := src.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	talk(t, src, a, 1, "alpha")
	out, err := src.ExportComponent(a, "feedf00d")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	digest, err := out.Digest()
	if err != nil {
		t.Fatal(err)
	}
	g, err := dst.BeginImport("feedf00d", out.Component)
	if err != nil {
		t.Fatal(err)
	}
	shipOutbound(t, out, g)
	if err := dst.CommitImport(g, digest, out.Metas); err != nil {
		t.Fatal(err)
	}
	var studyErr error
	src.removeStage = func(id, stage string) {
		if id == a && stage == "moving" {
			_, studyErr = src.StudyForm(w, a, nil)
		}
	}
	if err := src.RemoveMoved(out.Component, "feedf00d", src.StudiersOfEach(out.Component.TrunkIDs())); err != nil {
		t.Fatal(err)
	}
	src.removeStage = nil
	snap, err := src.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(studiesOf(snap), a) {
		t.Fatalf("a study that landed while %s moved away declares a form this node no longer has (study err %v)", a, studyErr)
	}
}

func moveWhole(t *testing.T, from, to *XwalBackend, id, token string) {
	t.Helper()
	out, err := from.ExportComponent(id, token)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	digest, err := out.Digest()
	if err != nil {
		t.Fatal(err)
	}
	g, err := to.BeginImport(token, out.Component)
	if err != nil {
		t.Fatal(err)
	}
	shipOutbound(t, out, g)
	if err := to.CommitImport(g, digest, out.Metas); err != nil {
		t.Fatal(err)
	}
	if err := from.RemoveMoved(out.Component, token, from.StudiersOfEach(out.Component.TrunkIDs())); err != nil {
		t.Fatal(err)
	}
}

func TestAnAriaThatMovesAwayAndBackCanBeStudiedAgain(t *testing.T) {
	home, away := moveBackend(t), moveBackend(t)
	ws := newWatchers(t, home, 2)
	a, w := ws[0], ws[1]
	talk(t, home, a, 1, "alpha")
	moveWhole(t, home, away, a, "feedf00d")
	moveWhole(t, away, home, a, "beefcafe")
	if home.Buried(a) {
		t.Fatalf("%s came back and is still buried", a)
	}
	if _, err := home.StudyForm(w, a, nil); err != nil {
		t.Fatalf("an aria that came back cannot be studied: %v", err)
	}
}

func TestAStudierThatMovesAwayAndBackStillHoldsWhatItStudies(t *testing.T) {
	home, away := moveBackend(t), moveBackend(t)
	src, _, err := home.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, home, 1)[0]
	if _, err := home.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	talk(t, home, w, 1, "alpha")
	moveWhole(t, home, away, w, "feedf00d")
	moveWhole(t, away, home, w, "beefcafe")
	if _, ok := startOf(home, src, w); !ok {
		t.Fatalf("%s came back declaring %s but is not in its study index", w, src)
	}
	at, err := home.FormAt(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := home.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := home.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	requireOwed(t, home, src, at.Version)
}

func TestEndingAStudyOfAFormStillHereAndAliveIsRefused(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	if err := be.EndStudy(w, src); err == nil {
		t.Fatal("the study of a live form here was ended")
	}
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(studiesOf(snap), src) {
		t.Fatal("the refused end still dropped the study")
	}
}

func TestEndingAStudyOfAFormHereThatCannotBeReadIsRefused(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "b"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	corruptBoundForm(t, dir, be, src)
	be2, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be2.Close() })
	if _, err := be2.FormState(src); err == nil {
		t.Fatal("the fixture's source still reads")
	}
	if err := be2.EndStudy(w, src); err == nil {
		t.Fatal("the study of a form here that cannot be read was ended as if it had left")
	}
	snap, err := be2.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(studiesOf(snap), src) {
		t.Fatal("the refused end still dropped the study")
	}
}

func TestTheStudiersOfAMovingTreeAreFoundInOneScan(t *testing.T) {
	be := moveBackend(t)
	var ids []string
	for i := 0; i < 5; i++ {
		id, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "b"}))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	w := newWatchers(t, be, 1)[0]
	for _, id := range ids {
		if _, err := be.StudyForm(w, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	scans := 0
	be.scanningDeclarations = func() { scans++ }
	got := be.StudiersOfEach(ids)
	be.scanningDeclarations = nil
	if scans != 1 {
		t.Fatalf("finding the studiers of %d forms scanned the bound forms %d times", len(ids), scans)
	}
	for _, id := range ids {
		if !slices.Equal(got[id], []string{w}) {
			t.Fatalf("studiers of %s: %v, want [%s]", id, got[id], w)
		}
	}
}

func TestARemovalOfAMovedComponentThatNoLongerStandsBuriesNothing(t *testing.T) {
	src := moveBackend(t)
	outfit, err := src.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{"credo": json.RawMessage(`"figaro"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	a, err := src.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	at := talk(t, src, a, 1, "alpha")
	b, _, err := src.ForkWith(a, at, birth("b"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := src.ExportComponent(a, "feedf00d")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := src.Remove(b, false); err != nil {
		t.Fatal(err)
	}
	if err := src.RemoveMoved(out.Component, "feedf00d", src.StudiersOfEach(out.Component.TrunkIDs())); err == nil {
		t.Fatal("a removal of a component that lost a node was not refused")
	}
	if src.Buried(a) {
		t.Fatalf("a refused removal buried %s", a)
	}
	if _, ok := src.Node(a); !ok {
		t.Fatalf("a refused removal removed %s", a)
	}
}

func TestAMoveSealsOnlyWhileEveryStudierWasTold(t *testing.T) {
	cases := []struct {
		name      string
		before    bool
		after     bool
		wantError error
	}{
		{name: "no studier: the move seals"},
		{name: "a studier the tells read: the move seals", before: true},
		{name: "a studier after the tells: refused to retry, nothing buried", after: true, wantError: ErrStudiersChanged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src, dst := moveBackend(t), moveBackend(t)
			outfit, err := src.CreateOutfit("o", form.Build(form.Snapshot{}, map[string]json.RawMessage{"credo": json.RawMessage(`"figaro"`)}, nil))
			if err != nil {
				t.Fatal(err)
			}
			a, err := src.CreateConversation(outfit)
			if err != nil {
				t.Fatal(err)
			}
			w, err := src.CreateConversation(outfit)
			if err != nil {
				t.Fatal(err)
			}
			talk(t, src, a, 1, "alpha")
			if tc.before {
				if _, err := src.StudyForm(w, a, nil); err != nil {
					t.Fatal(err)
				}
			}
			out, err := src.ExportComponent(a, "feedf00d")
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			digest, err := out.Digest()
			if err != nil {
				t.Fatal(err)
			}
			g, err := dst.BeginImport("feedf00d", out.Component)
			if err != nil {
				t.Fatal(err)
			}
			shipOutbound(t, out, g)
			if err := dst.CommitImport(g, digest, out.Metas); err != nil {
				t.Fatal(err)
			}
			told := src.StudiersOfEach(out.Component.TrunkIDs())
			if tc.after {
				if _, err := src.retainStudy(a, w, 1); err != nil {
					t.Fatal(err)
				}
			}
			err = src.RemoveMoved(out.Component, "feedf00d", told)
			if !errors.Is(err, tc.wantError) || (tc.wantError == nil && err != nil) {
				t.Fatalf("err %v, want %v", err, tc.wantError)
			}
			_, here := src.Node(a)
			if here != (tc.wantError != nil) || (here && src.Buried(a)) {
				t.Fatalf("after the move %s is here %v buried %v", a, here, src.Buried(a))
			}
			if tc.wantError != nil {
				if err := src.RemoveMoved(out.Component, "feedf00d", src.StudiersOfEach(out.Component.TrunkIDs())); err != nil {
					t.Fatalf("the next settle, telling the newcomer, did not seal: %v", err)
				}
			}
		})
	}
}

func TestAMoveSealJudgesTheStudiersFoldedAheadOfItInItsBatch(t *testing.T) {
	cases := []struct {
		name       string
		ahead      string
		wantErr    error
		wantSealed bool
	}{
		{name: "nothing ahead: sealed", wantSealed: true},
		{name: "a newcomer's register ahead in the same batch: refused to retry", ahead: "register newcomer", wantErr: ErrStudiersChanged},
		{name: "a told studier's drop ahead: sealed, no retry", ahead: "drop told", wantSealed: true},
		{name: "a told studier registering again ahead: sealed", ahead: "register told", wantSealed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be, err := NewXwalBackend(t.TempDir(), 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { be.Close() })
			src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "moving"}))
			if err != nil {
				t.Fatal(err)
			}
			ws := newWatchers(t, be, 2)
			if _, err := be.StudyForm(ws[0], src, nil); err != nil {
				t.Fatal(err)
			}
			told := be.StudiersOfEach([]string{src})[src]
			be.dropForm(src)
			f, err := be.form(src)
			if err != nil {
				t.Fatal(err)
			}
			var added bool
			var batch []*formWrite
			switch tc.ahead {
			case "register newcomer":
				batch = append(batch, &formWrite{decide: registerDecision(ws[1], 1, &added)})
			case "register told":
				batch = append(batch, &formWrite{decide: registerDecision(ws[0], 1, &added)})
			case "drop told":
				batch = append(batch, &formWrite{decide: droppedDecision(ws[0], true)})
			}
			seal, _ := sealWrite("moved", 0, keptByNoneUntold(told))
			batch = append(batch, seal)
			runInOneBatch(t, f, batch)
			for _, w := range batch[:len(batch)-1] {
				if w.result.err != nil {
					t.Fatalf("the write ahead of the seal: %v", w.result.err)
				}
			}
			if err := seal.result.err; !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("seal err %v, want %v", err, tc.wantErr)
			}
			if f.Tombstoned() != tc.wantSealed {
				t.Fatalf("sealed %v, want %v", f.Tombstoned(), tc.wantSealed)
			}
		})
	}
}
