package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/store"
)

type windowServed struct {
	Patches []message.Patch
	Changes int
	Resync  bool
	Served  bool
}

func asked(ps []message.Patch, changes int, resync, ok bool) string {
	raw, _ := json.Marshal(windowServed{ps, changes, resync, ok})
	return string(raw)
}

// walkedStory is one figaro's history as it grows, and what a deriver would
// hold of it: the last record each form was told at.
type walkedStory struct {
	t     *testing.T
	r     *rand.Rand
	be    *store.XwalBackend
	aria  string
	forms []string
	seen  map[string]bool
	late  []arialog.Entry[message.Message]
	told  map[string]uint64
	walks []*store.StudyWalk
	asks  int
	late1 int
}

func (s *walkedStory) log() arialog.Log[message.Message] {
	log, err := s.be.OpenFigIR(s.aria)
	if err != nil {
		s.t.Fatal(err)
	}
	return log
}

func (s *walkedStory) observe() {
	var ids []string
	for _, f := range s.forms {
		if s.seen[f] {
			ids = append(ids, f)
		}
	}
	s.be.SetObservedForms(s.aria, ids)
}

func (s *walkedStory) deliver() {
	for _, e := range s.late {
		if err := formdelta.RecordDelivered(s.be, s.aria, s.log(), e); err != nil {
			s.t.Fatal(err)
		}
	}
	s.late = nil
}

func (s *walkedStory) change() {
	f := s.forms[s.r.Intn(len(s.forms))]
	key := []string{"goal", "note", "a.b", "a.c"}[s.r.Intn(4)]
	if _, err := s.be.ApplyForm(f, returnPatch(map[string]string{key: fmt.Sprint(s.r.Intn(4))})); err != nil {
		s.t.Fatal(err)
	}
}

func (s *walkedStory) startAWalk() {
	from := uint64(0)
	if s.r.Intn(2) == 0 {
		from = ^uint64(0)
		for _, f := range s.forms {
			if s.seen[f] {
				from = min(from, s.told[f])
			}
		}
		if from == ^uint64(0) {
			from = 0
		}
	}
	s.walks = append(s.walks, s.be.WalkStudyRows(s.aria, from))
}

func (s *walkedStory) compare(e arialog.Entry[message.Message], when string) {
	for i, w := range s.walks {
		w.See(e)
		for f := range e.StudyVersions {
			want := asked(s.be.StudyWindow(s.aria, s.told[f], e.LT, f))
			if got := asked(w.Window(f, s.told[f], e)); got != want {
				s.t.Fatalf("%s, walk %d, record %d, form %s after %d:\nwalk   %s\nwindow %s", when, i, e.LT, f, s.told[f], got, want)
			}
			s.asks++
		}
	}
}

func (s *walkedStory) record() {
	msg := message.Message{Role: message.RoleInput}
	switch s.r.Intn(8) {
	case 0, 1, 2:
		msg.Role = message.RoleOutput
	case 3:
		f := s.forms[s.r.Intn(len(s.forms))]
		s.seen[f] = !s.seen[f]
		msg.Study = &message.StudyMark{FormID: f, Began: s.seen[f]}
		s.observe()
	}
	e, err := s.log().Append(arialog.Entry[message.Message]{Payload: msg})
	if err != nil {
		s.t.Fatal(err)
	}
	s.late = append(s.late, e)
	if s.r.Intn(4) == 0 {
		s.compare(e, "before its row is written")
		s.late1++
	}
	s.deliver()
	s.compare(e, "at its row")
	if s.r.Intn(4) == 0 {
		s.compare(e, "asked again")
	}
	if msg.Role != message.RoleInput || s.r.Intn(4) == 0 {
		return
	}
	for _, w := range s.walks {
		w.Told(e, func(string) bool { return false })
	}
	for f := range e.StudyVersions {
		s.told[f] = e.LT
	}
	if msg.Study != nil && !msg.Study.Began {
		for _, w := range s.walks {
			w.End(msg.Study.FormID, e)
		}
		s.told[msg.Study.FormID] = e.LT
	}
}

func (s *walkedStory) fork() {
	child, _, err := s.be.ForkWith(s.aria, 0, returnPatch(map[string]string{"mantra": `"child"`}))
	if err != nil {
		s.t.Fatal(err)
	}
	s.aria, s.walks = child, nil
	s.observe()
	s.startAWalk()
}

func TestAWalkServesWhatAWindowServes(t *testing.T) {
	asks, late, forks := 0, 0, 0
	for seed := range int64(60) {
		s := walkedStory{t: t, r: rand.New(rand.NewSource(seed)), be: returnBackend(t), seen: map[string]bool{}, told: map[string]uint64{}}
		outfit, err := s.be.CreateOutfit("o", returnPatch(map[string]string{"credo": `"figaro"`}))
		if err != nil {
			t.Fatal(err)
		}
		if s.aria, err = s.be.CreateConversation(outfit); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			f, _, err := s.be.CreateForm("", returnPatch(map[string]string{"goal": `"born"`}))
			if err != nil {
				t.Fatal(err)
			}
			s.forms = append(s.forms, f)
			s.seen[f] = s.r.Intn(3) > 0
		}
		s.observe()
		s.startAWalk()
		for range 70 {
			switch n := s.r.Intn(20); {
			case n < 9:
				s.change()
			case n < 18:
				s.record()
			case n < 19:
				s.startAWalk()
			case s.r.Intn(4) == 0:
				s.fork()
				forks++
			}
		}
		asks, late = asks+s.asks, late+s.late1
	}
	t.Logf("%d asks, the same from the walk and the window; %d records asked before their row was written, %d forks", asks, late, forks)
	if asks < 3000 || late < 100 || forks < 10 {
		t.Errorf("the draw proved little")
	}
}

func deriverFor(s liveStudy) *Deriver { return NewDeriver(returnView{be: s.be, id: s.w}, nil) }

func (s liveStudy) texts(d *Deriver, e arialog.Entry[message.Message]) (message.Message, []string) {
	msg, snap, _ := d.Next(e)
	return msg, StudyReminderTexts(msg, snap)
}

// An entry can encode to nothing; it is then never committed, and its window
// rides the next record that carries bytes.
func TestAWindowOfAnEmptyRecordRidesTheNext(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`}, nil)
	log, err := s.be.OpenFigIR(s.w)
	if err != nil {
		t.Fatal(err)
	}
	d := deriverFor(s)
	for _, e := range log.Read() {
		if msg, _, ok := d.Next(e); ok {
			d.Commit(e, msg)
		}
	}
	s.set("goal", `"b"`)
	empty := returnRecord(t, s.be, s.w, nil)
	_, first := s.texts(d, empty)
	_, again := s.texts(d, empty)
	if len(first) != 1 || !slices.Equal(first, again) {
		t.Fatalf("one record asked twice says %q, then %q", first, again)
	}
	s.set("goal", `"c"`)
	msg, got := s.texts(d, returnRecord(t, s.be, s.w, nil))
	want := []string{Reminder("study:"+s.a, fmt.Sprintf(`{"changes":2,"set":{"goal":"c"},"version":%d}`, msg.StudyAt[s.a]))}
	if !slices.Equal(got, want) {
		t.Fatalf("told %q\nwant %q", got, want)
	}
}

// A mark says no version when nothing is told beside it, as in 0.104.13.
// A study of one key of which nothing is set yet has nothing to tell: its first
// mark says the version it stands at, as in 0.104.13, whose window held the
// patches of every key. A mark that ends a study, or begins one again that has
// not moved, says none: 241 begin marks of the live store on 12-26 are such.
func TestAMarkWithNothingToldNamesItsVersionTheFirstTimeAlone(t *testing.T) {
	for _, c := range []struct {
		name          string
		listed        []string
		first, change string
	}{
		{"one key, nothing of it set", []string{"absent"}, `,"version":N`, ""},
		{"the whole form", nil, `,"state":{"goal":"a"},"version":N`, `{"changes":1,"set":{"goal":"b"},"version":N}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := studyLive(t, map[string]string{"goal": `"a"`}, c.listed)
			began := newestLT(t, s.be, s.w)
			s.set("goal", `"b"`)
			changed := returnRecord(t, s.be, s.w, nil).LT
			again := returnRecord(t, s.be, s.w, &message.StudyMark{FormID: s.a, Began: true}).LT
			ended := returnRecord(t, s.be, s.w, &message.StudyMark{FormID: s.a}).LT
			afresh := returnRecord(t, s.be, s.w, &message.StudyMark{FormID: s.a, Began: true}).LT

			mark := func(rest string) []string {
				return []string{Reminder("study", `{"form":"`+s.a+`","observing":`+rest+`}`)}
			}
			want := map[uint64][]string{began: mark(`true` + c.first), changed: nil, again: mark(`true`), ended: mark(`false`), afresh: mark(`true`)}
			if c.change != "" {
				want[changed] = []string{Reminder("study:"+s.a, c.change)}
				want[afresh] = mark(`true,"state":{"goal":"b"},"version":N`)
			}
			log, err := s.be.OpenFigIR(s.w)
			if err != nil {
				t.Fatal(err)
			}
			d := deriverFor(s)
			for _, e := range log.Read() {
				msg, texts := s.texts(d, e)
				for i, text := range texts {
					texts[i] = s.version.ReplaceAllString(text, `"version":N`)
				}
				if told, asked := want[e.LT]; asked && !slices.Equal(texts, told) {
					t.Errorf("record %d says %q\nwant %q", e.LT, texts, told)
				}
				if msg.Role == message.RoleInput {
					d.Commit(e, msg)
				}
			}
		})
	}
}

// Rendered anew, a study since dropped is told as it was told then: its own
// words, nothing behind the drop, and whole when it is begun again. What the
// form says today, or that it is gone, changes no old turn.
func TestADroppedStudyIsToldAsItWasThen(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`, "note": `"n"`}, nil)
	anew := func() map[uint64][]string {
		t.Helper()
		log, err := s.be.OpenFigIR(s.w)
		if err != nil {
			t.Fatal(err)
		}
		d, out := deriverFor(s), map[uint64][]string{}
		for _, e := range log.Read() {
			msg, texts := s.texts(d, e)
			for _, text := range texts {
				out[e.LT] = append(out[e.LT], s.version.ReplaceAllString(text, `"version":N`))
			}
			if msg.Role == message.RoleInput {
				d.Commit(e, msg)
			}
		}
		return out
	}
	began := newestLT(t, s.be, s.w)
	s.set("goal", `"b"`)
	changed := returnRecord(t, s.be, s.w, nil).LT
	if _, err := s.be.DropForm(s.w, s.a); err != nil {
		t.Fatal(err)
	}
	s.be.SetObservedForms(s.w, nil)
	ended := returnRecord(t, s.be, s.w, &message.StudyMark{FormID: s.a}).LT
	s.set("goal", `"c"`)
	drop := func(key string) {
		snap, err := s.be.FormState(s.a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.be.ApplyForm(s.a, form.Build(snap, nil, []string{key})); err != nil {
			t.Fatal(err)
		}
	}
	drop("note")
	quiet := returnRecord(t, s.be, s.w, nil).LT
	then := anew()
	want := map[uint64][]string{
		began:   {Reminder("study", `{"form":"`+s.a+`","observing":true,"state":{"goal":"a","note":"n"},"version":N}`)},
		changed: {Reminder("study:"+s.a, `{"changes":1,"set":{"goal":"b"},"version":N}`)},
		ended:   {Reminder("study", `{"form":"`+s.a+`","observing":false}`)},
		quiet:   nil,
	}
	for lt, texts := range want {
		if !slices.Equal(then[lt], texts) {
			t.Errorf("record %d says %q\nwant %q", lt, then[lt], texts)
		}
	}
	if _, err := s.be.StudyForm(s.w, s.a, nil); err != nil {
		t.Fatal(err)
	}
	s.be.SetObservedForms(s.w, []string{s.a})
	again := returnRecord(t, s.be, s.w, &message.StudyMark{FormID: s.a, Began: true}).LT
	s.set("goal", `"d"`, "note", `"m"`)
	now := anew()
	for lt := range then {
		if !slices.Equal(now[lt], then[lt]) {
			t.Errorf("record %d says %q since, it said %q", lt, now[lt], then[lt])
		}
	}
	if whole := []string{Reminder("study", `{"form":"`+s.a+`","observing":true,"state":{"goal":"c"},"version":N}`)}; !slices.Equal(now[again], whole) {
		t.Errorf("begun again it says %q\nwant %q", now[again], whole)
	}
}

// The mark says how many keys its limit left out, exactly, and says nothing
// where it left out none.
func TestAMarkCountsTheKeysItLeavesOut(t *testing.T) {
	const keys = 12
	born := map[string]string{}
	for i := range keys {
		born[fmt.Sprintf("k%02d", i)] = fmt.Sprintf("%q", fmt.Sprintf("%01000d", i))
	}
	for _, big := range []bool{true, false} {
		if !big {
			born = map[string]string{"goal": `"a"`}
		}
		s := studyLive(t, born, nil)
		log, err := s.be.OpenFigIR(s.w)
		if err != nil {
			t.Fatal(err)
		}
		d := deriverFor(s)
		for _, e := range log.Read() {
			_, texts := s.texts(d, e)
			if e.Payload.Study == nil {
				continue
			}
			var mark struct {
				State  map[string]json.RawMessage `json:"state"`
				Elided string                     `json:"elided"`
			}
			body := texts[0][len("<system-reminder name=\"study\">\n") : len(texts[0])-len("\n</system-reminder>")]
			if err := json.Unmarshal([]byte(body), &mark); err != nil {
				t.Fatalf("%v in %q", err, body)
			}
			left := len(born) - len(mark.State)
			if big != (left > 0) {
				t.Fatalf("%d of %d keys shown", len(mark.State), len(born))
			}
			if want := form.ElisionHint(s.a, left); mark.Elided != want {
				t.Errorf("the mark says %q, %d keys are left out: %q", mark.Elided, left, want)
			}
		}
	}
}

// A fork's birth record carries no stamp, so its first turn tells the form
// from nothing again, over its parent's row and its own. What stood or came
// and went before that is no removal to it: it hears the state, as in
// 0.104.13, whose net difference against nothing has no removal.
func TestAForksFirstTurnTellsNoRemovalOfWhatItWasNotTold(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`, "queue.old.state": `"open"`}, nil)
	child, _, err := s.be.ForkWith(s.w, 0, returnPatch(map[string]string{"mantra": `"child"`}))
	if err != nil {
		t.Fatal(err)
	}
	s.be.SetObservedForms(child, nil)
	returnRecord(t, s.be, child, nil)
	drop := func(key string) {
		t.Helper()
		snap, err := s.be.FormState(s.a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.be.ApplyForm(s.a, form.Build(snap, nil, []string{key})); err != nil {
			t.Fatal(err)
		}
	}
	drop("queue.old")
	for i := range 330 {
		entry := fmt.Sprintf("queue.k%d", i%7)
		s.set(entry+".state", `"open"`, "goal", fmt.Sprint(i))
		drop(entry)
	}
	s.set("queue.stays.state", `"open"`)
	s.be.SetObservedForms(child, []string{s.a})
	e := returnRecord(t, s.be, child, nil)
	s.w = child
	_, texts := s.texts(deriverFor(s), e)
	want := Reminder("study:"+s.a, `{"changes":1,"set":{"goal":329,"queue.stays.state":"open"},"version":N}`)
	if len(texts) != 1 || s.version.ReplaceAllString(texts[0], `"version":N`) != want {
		t.Errorf("the child is told %.1200q\nwant %q", texts, want)
	}
}

// What lies before the walk, or was let go because a stamped record no longer
// named its form, is asked the old way: the walk does not have it.
func TestAWindowTheWalkDoesNotHaveIsAskedTheOldWay(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`}, nil)
	other, _, err := s.be.CreateForm("", returnPatch(map[string]string{"goal": `"o"`}))
	if err != nil {
		t.Fatal(err)
	}
	began := newestLT(t, s.be, s.w)
	s.set("goal", `"b"`)
	middle := returnRecord(t, s.be, s.w, nil)
	s.set("goal", `"c"`)
	last := returnRecord(t, s.be, s.w, nil)
	none := func(string) bool { return false }
	same := func(w *store.StudyWalk, after uint64, e arialog.Entry[message.Message], changes int, what string) {
		t.Helper()
		want := asked(s.be.StudyWindow(s.w, after, e.LT, s.a))
		got := asked(w.Window(s.a, after, e))
		_, n, _, ok := w.Window(s.a, after, e)
		if got != want || !ok || n != changes {
			t.Errorf("%s: the walk says %s\nthe window %s, %d changes wanted", what, got, want, changes)
		}
	}

	w := s.be.WalkStudyRows(s.w, middle.LT)
	w.See(last)
	same(w, began, last, 2, "a window that begins before the walk")

	s.set("goal", `"d"`)
	s.modelSpeaks()
	s.be.SetObservedForms(s.w, []string{other})
	without := returnRecord(t, s.be, s.w, nil)
	s.be.SetObservedForms(s.w, []string{s.a, other})
	s.set("goal", `"e"`)
	again := returnRecord(t, s.be, s.w, nil)
	w = s.be.WalkStudyRows(s.w, last.LT)
	w.See(without)
	w.Told(without, none)
	w.See(again)
	// One change in the row let go, and the five since the form's birth in the
	// last one: a record that did not name the form came before it.
	same(w, last.LT, again, 6, "a window over a row that was let go")
}

// The birth record of a fork carries no stamp. Its row may be written alone,
// before the first message: the next catch-up still knows what the parent was
// told, and says only what changed.
func TestAForkCaughtUpAtItsBirthIsToldOnlyWhatChanged(t *testing.T) {
	s := studyLive(t, map[string]string{"goal": `"a"`, "note": `"n"`}, nil)
	encode := func(m message.Message, snap form.Snapshot) ([]json.RawMessage, error) {
		raw, err := json.Marshal(append([]string{fmt.Sprint(m.LogicalTime)}, StudyReminderTexts(m, snap)...))
		return []json.RawMessage{raw}, err
	}
	catchUp := func(id string) string {
		t.Helper()
		log, err := s.be.OpenFigIR(id)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.be.OpenTranslator(id, "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CatchUp(CatchUpConfig{Context: context.Background(), Log: log, Translator: rows, Form: returnView{be: s.be, id: id}, Fingerprint: "f", Provider: "test", Channel: "test", Encode: encode}); err != nil {
			t.Fatal(err)
		}
		tail, _ := rows.PeekTail()
		return string(tail.Payload[0])
	}
	returnRecord(t, s.be, s.w, nil)
	catchUp(s.w)
	for _, quiet := range []bool{true, false} {
		child, _, err := s.be.ForkWith(s.w, 0, returnPatch(map[string]string{"mantra": `"child"`}))
		if err != nil {
			t.Fatal(err)
		}
		s.be.SetObservedForms(child, nil)
		returnRecord(t, s.be, child, nil)
		catchUp(child)
		if !quiet {
			s.set("goal", `"b"`)
		}
		s.be.SetObservedForms(child, []string{s.a})
		returnRecord(t, s.be, child, nil)
		told := catchUp(child)
		if strings.Contains(told, "note") || strings.Contains(told, `\"goal\":\"b\"`) == quiet {
			t.Errorf("quiet %v: the fork is told %s", quiet, told)
		}
	}
}
