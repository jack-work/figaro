package provider

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/store"
)

type returnView struct {
	be *store.XwalBackend
	id string
}

func (v returnView) PatchesBetween(after, upTo uint64) ([]message.Patch, error) {
	vps, err := v.be.FormPatchesBetween(v.id, after, upTo)
	if err != nil {
		return nil, err
	}
	out := make([]message.Patch, 0, len(vps))
	for _, vp := range vps {
		out = append(out, vp.Patch)
	}
	return out, nil
}

func (v returnView) StudyWindow(after, upTo uint64, fid string) ([]message.Patch, int, bool, bool) {
	return v.be.StudyWindow(v.id, after, upTo, fid)
}

func returnBackend(t *testing.T) *store.XwalBackend {
	t.Helper()
	be, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	return be
}

func returnPatch(kv map[string]string) message.Patch {
	set := map[string]json.RawMessage{}
	for k, v := range kv {
		set[k] = json.RawMessage(v)
	}
	return form.Build(form.Snapshot{}, set, nil)
}

func returnRecord(t *testing.T, be *store.XwalBackend, w string, mark *message.StudyMark) arialog.Entry[message.Message] {
	t.Helper()
	log, err := be.OpenFigIR(w)
	if err != nil {
		t.Fatal(err)
	}
	e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput, Study: mark}})
	if err != nil {
		t.Fatal(err)
	}
	if err := formdelta.RecordDelivered(be, w, log, e); err != nil {
		t.Fatal(err)
	}
	return e
}

func returnShip(t *testing.T, from, to *store.XwalBackend, id, token string) *store.Outbound {
	t.Helper()
	out, err := from.ExportComponent(id, token)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := out.Digest()
	if err != nil {
		t.Fatal(err)
	}
	g, err := to.BeginImport(token, out.Component)
	if err != nil {
		t.Fatal(err)
	}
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
	if err := to.CommitImport(g, digest, out.Metas); err != nil {
		t.Fatal(err)
	}
	return out
}

type endFailingTeller struct {
	*store.XwalBackend
	failEnd int
}

func (f *endFailingTeller) EndStudy(aria, id string) error {
	if f.failEnd > 0 {
		f.failEnd--
		return errors.New("zz7: seam: end study fails")
	}
	return f.XwalBackend.EndStudy(aria, id)
}

// returnDerive runs the model's deriver over the studier's IR as the agent does and
// returns the reminder texts per LT.
func returnDerive(t *testing.T, be *store.XwalBackend, w, a string) map[uint64][]string {
	t.Helper()
	log, err := be.OpenFigIR(w)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDeriver(returnView{be: be, id: w}, map[string]Form{a: returnView{be: be, id: a}})
	out := map[uint64][]string{}
	for _, e := range log.Read() {
		msg, snap, ok := d.Next(e)
		if !ok {
			continue
		}
		out[e.LT] = StudyReminderTexts(msg, snap)
		d.Commit(e, msg)
	}
	return out
}

// A study ends at its source's move but the store cannot end it (the named
// residual), and the form comes back before the studier's next record: the
// studier still declares it, and its next block shows the form as it is, not
// a death merged from before the study ended.
func TestAStudyEndedAtAMoveIsNotShownDeadWhenItsFormComesBack(t *testing.T) {
	src, dst := returnBackend(t), returnBackend(t)
	outfit, err := src.CreateOutfit("o", returnPatch(map[string]string{"credo": `"figaro"`}))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := src.CreateConversation(outfit)
	w, _ := src.CreateConversation(outfit)
	if _, err := src.ApplyForm(a, returnPatch(map[string]string{"brief": `"b"`})); err != nil {
		t.Fatal(err)
	}
	decl, err := src.StudyForm(w, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	src.SetObservedForms(w, decl.Studies)
	returnRecord(t, src, w, &message.StudyMark{FormID: a, Began: true})
	if _, err := src.ApplyForm(a, returnPatch(map[string]string{"k": `"tail"`})); err != nil {
		t.Fatal(err)
	}
	returnRecord(t, src, w, nil)
	out := returnShip(t, src, dst, a, "feedf00d")
	release := src.HoldGoing([]string{a})
	if err := formdelta.TellMovedAway(&endFailingTeller{XwalBackend: src, failEnd: 1}, a, "node-b"); err == nil {
		t.Fatal("the fixture's EndStudy did not fail")
	}
	if err := src.RemoveMoved(out.Component, "feedf00d", src.StudiersOfEach(out.Component.TrunkIDs())); err != nil {
		t.Fatal(err)
	}
	release()
	told := newestLT(t, src, w)
	if _, err := dst.ApplyForm(a, returnPatch(map[string]string{"away": `"on-b"`})); err != nil {
		t.Fatal(err)
	}
	back := returnShip(t, dst, src, a, "deadbeef")
	if err := dst.RemoveMoved(back.Component, "deadbeef", dst.StudiersOfEach(back.Component.TrunkIDs())); err != nil {
		t.Fatal(err)
	}
	if _, err := src.ApplyForm(a, returnPatch(map[string]string{"home": `"again"`})); err != nil {
		t.Fatal(err)
	}
	last := returnRecord(t, src, w, nil)

	texts := returnDerive(t, src, w, a)
	if len(texts[told]) == 0 || !strings.Contains(strings.Join(texts[told], " "), `"exists":false`) {
		t.Fatalf("the fixture's told record did not show the death: %q", texts[told])
	}
	after := strings.Join(texts[last.LT], " ")
	if strings.Contains(after, `"exists":false`) {
		t.Fatalf("the form is here, and the studier's next block says it does not exist: %s", after)
	}
	if !strings.Contains(after, `"again"`) {
		t.Fatalf("the next block does not show the form as it is: %s", after)
	}
}

func newestLT(t *testing.T, be *store.XwalBackend, w string) uint64 {
	t.Helper()
	log, err := be.OpenFigIR(w)
	if err != nil {
		t.Fatal(err)
	}
	es := log.Read()
	return es[len(es)-1].LT
}
