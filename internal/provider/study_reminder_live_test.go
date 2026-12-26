package provider

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/store"
)

type liveStudy struct {
	t       *testing.T
	be      *store.XwalBackend
	w, a    string
	version *regexp.Regexp
}

func studyLive(t *testing.T, born map[string]string, keys []string) liveStudy {
	t.Helper()
	be := returnBackend(t)
	outfit, err := be.CreateOutfit("o", returnPatch(map[string]string{"credo": `"figaro"`}))
	if err != nil {
		t.Fatal(err)
	}
	w, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := be.CreateForm("", returnPatch(born))
	if err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(w, a, keys)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(w, decl.Studies)
	returnRecord(t, be, w, &message.StudyMark{FormID: a, Began: true})
	return liveStudy{t: t, be: be, w: w, a: a, version: regexp.MustCompile(`"version":\d+`)}
}

func (s liveStudy) set(kv ...string) {
	s.t.Helper()
	for i := 0; i < len(kv); i += 2 {
		snap, err := s.be.FormState(s.a)
		if err != nil {
			s.t.Fatal(err)
		}
		if _, err := s.be.ApplyForm(s.a, form.Build(snap, map[string]json.RawMessage{kv[i]: json.RawMessage(kv[i+1])}, nil)); err != nil {
			s.t.Fatal(err)
		}
	}
}

func (s liveStudy) modelSpeaks() {
	s.t.Helper()
	log, err := s.be.OpenFigIR(s.w)
	if err != nil {
		s.t.Fatal(err)
	}
	e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleOutput}})
	if err != nil {
		s.t.Fatal(err)
	}
	if err := formdelta.RecordDelivered(s.be, s.w, log, e); err != nil {
		s.t.Fatal(err)
	}
}

func (s liveStudy) requireTold(body string) {
	s.t.Helper()
	e := returnRecord(s.t, s.be, s.w, nil)
	want := ""
	if body != "" {
		want = Reminder("study:"+s.a, body)
	}
	got := s.version.ReplaceAllString(strings.Join(returnDerive(s.t, s.be, s.w, s.a)[e.LT], "\n"), `"version":N`)
	if got != want {
		s.t.Errorf("told %.900s\nwant %.900s", got, want)
	}
}

func TestANewReminderSaysHowManyChangesItsWindowHeld(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`}, nil)
	s.set("goal", `"b"`, "note", `"n"`, "goal", `"c"`)
	s.requireTold(`{"changes":3,"set":{"goal":"c","note":"n"},"version":N}`)
	s.set("goal", `"d"`)
	s.modelSpeaks()
	s.set("goal", `"e"`)
	s.requireTold(`{"changes":2,"set":{"goal":"e"},"version":N}`)
	for i := range 40 {
		s.set("goal", fmt.Sprint(i))
	}
	s.requireTold(`{"changes":1,"set":{"goal":39},"version":N}`)
	s.requireTold("")
}

func TestANewReminderOfAListedStudyCountsWhatItShows(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`, "private": `"p"`}, []string{"goal"})
	s.set("goal", `"b"`, "private", `"q"`, "goal", `"c"`)
	s.requireTold(`{"changes":2,"set":{"goal":"c"},"version":N}`)
}

func TestANewReminderTellsAKeyThatCameBack(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`, "note": `"n"`}, nil)
	s.set("goal", `"b"`, "goal", `"a"`)
	s.requireTold(`{"changes":2,"set":{"goal":"a"},"version":N}`)
	s.set("goal", `"b"`)
	s.modelSpeaks()
	s.set("goal", `"a"`, "note", `"m"`)
	s.requireTold(`{"changes":3,"set":{"goal":"a","note":"m"},"version":N}`)
}

func TestABigOlderValueHidesNoLaterKey(t *testing.T) {
	big := strings.Repeat("x", 9000)
	s := studyLive(t, map[string]string{"a": `"` + big + `"`, "z": `1`}, nil)
	s.set("a", `"small"`, "z", `2`)
	s.requireTold(`{"changes":2,"set":{"a":"small","z":2},"version":N}`)
	s.set("a", `"`+big+`"`, "z", `3`)
	s.requireTold(`{"changes":2,"set":{"a":` + string(mustJSON(`"`+big[:2047]+"…")) + `,"z":3},"version":N}`)
}

func TestAWindowTheModelsRecordClosedIsReadFromItsRow(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`}, nil)
	s.set("goal", `"b"`, "goal", `"c"`)
	s.modelSpeaks()
	e := returnRecord(t, s.be, s.w, nil)
	log, err := s.be.OpenFigIR(s.w)
	if err != nil {
		t.Fatal(err)
	}
	from := uint64(0)
	for _, r := range log.Read() {
		if r.Payload.Study != nil {
			from = r.LT
		}
	}
	ps, changes, _, ok := s.be.StudyWindow(s.w, from, e.LT, s.a)
	if !ok || len(ps) != 1 || changes != 2 {
		t.Fatalf("the row at the model's record is passed by: served %v, %d patches, %d changes", ok, len(ps), changes)
	}
	quiet := returnRecord(t, s.be, s.w, nil)
	if ps, _, _, ok := s.be.StudyWindow(s.w, e.LT, quiet.LT, s.a); !ok || len(ps) != 0 {
		t.Fatalf("a window in which nothing changed: served %v, %d patches", ok, len(ps))
	}
}

func TestAForkReadsTheWindowItsParentsRowClosed(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`}, nil)
	began := newestLT(t, s.be, s.w)
	s.set("goal", `"b"`, "goal", `"c"`)
	s.modelSpeaks()
	atTheParent := newestLT(t, s.be, s.w)
	child, _, err := s.be.ForkWith(s.w, 0, returnPatch(map[string]string{"mantra": `"child"`}))
	if err != nil {
		t.Fatal(err)
	}
	s.be.SetObservedForms(child, []string{s.a})
	e := returnRecord(t, s.be, child, nil)
	if e.LT <= atTheParent {
		t.Fatalf("the child's record stands at %d, its parent's row at %d", e.LT, atTheParent)
	}
	ps, changes, _, ok := s.be.StudyWindow(child, began, e.LT, s.a)
	if !ok || len(ps) != 1 || changes != 2 {
		t.Fatalf("the parent's row is passed by: served %v, %d patches, %d changes", ok, len(ps), changes)
	}
	s.w = child
	s.set("goal", `"d"`)
	s.requireTold(`{"changes":1,"set":{"goal":"d"},"version":N}`)
}
