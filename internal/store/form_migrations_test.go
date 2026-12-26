package store

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func TestALegacyMarkCountsAsAppliedAndIsRecordedOnlyAsAName(t *testing.T) {
	f := schemaFile{GrantsMoved: true, QuotaMirror: true}
	if !f.applied("grants-moved") || !f.applied(quotaMirrorName) {
		t.Fatal("a legacy mark did not count as applied")
	}
	for _, m := range pendingFormMigrations(f) {
		if m.Name == "grants-moved" {
			t.Fatal("grants-moved still pending with its legacy mark set")
		}
	}
	f.markApplied()
	if f.GrantsMoved || f.QuotaMirror {
		t.Fatal("a legacy mark is still written")
	}
	if !slices.Contains(f.Applied, "grants-moved") || !slices.Contains(f.Applied, quotaMirrorName) {
		t.Fatalf("applied = %v", f.Applied)
	}
}

func TestPlanStepsNamesEachPendingFormMigration(t *testing.T) {
	root := t.TempDir()
	be, err := NewXwalBackend(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(root)
	if err != nil {
		t.Fatal(err)
	}
	f.Applied = nil
	if err := writeSchema(root, f); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanSteps(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range formMigrations {
		if !slices.Contains(plan.Steps, m.Name) {
			t.Fatalf("plan %v does not name %s", plan.Steps, m.Name)
		}
	}
}

func TestAListShapedStudyIsKeyedAtOpenAndKeepsItsReference(t *testing.T) {
	root := t.TempDir()
	be := openStore(t, root)
	src, _, err := be.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"brief": json.RawMessage(`"b"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	outfit, err := be.CreateOutfit("o", setPatch(map[string]string{"system.model": "m"}))
	if err != nil {
		t.Fatal(err)
	}
	w, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyFormPrivileged(w, form.Build(form.Snapshot{}, nil, []string{StudiesKey, form.StudyKeysKey})); err != nil {
		t.Fatal(err)
	}
	list, _ := json.Marshal([]string{src})
	if _, err := be.ApplyFormPrivileged(w, form.Build(form.Snapshot{}, map[string]json.RawMessage{StudiesKey: list}, nil)); err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(root)
	if err != nil {
		t.Fatal(err)
	}
	f.Applied = slices.DeleteFunc(f.Applied, func(n string) bool { return n == "studies-keyed" })
	if err := writeSchema(root, f); err != nil {
		t.Fatal(err)
	}

	be = openStore(t, root)
	defer be.Close()
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if ids := form.Studies(snap); !slices.Equal(ids, []string{src}) {
		t.Fatalf("studies after open = %v, want [%s]", ids, src)
	}
	if g := form.StudyGlobs(snap, src); !slices.Equal(g, []string{form.WholeFormGlob}) {
		t.Fatalf("globs after open = %v, want [**]", g)
	}
	if got := studiers(be, src); !slices.Contains(got, bare(w)) {
		t.Fatalf("the migrated study is not in the study index: %v", got)
	}
	if f, err := readSchema(root); err != nil || !slices.Contains(f.Applied, "studies-keyed") {
		t.Fatalf("studies-keyed not recorded: %+v %v", f.Applied, err)
	}
}

func TestListShapedStudiesAreKeyedBeforeTheLibrettosFold(t *testing.T) {
	dir := t.TempDir()
	fx := buildLegacyStore(t, dir)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := json.Marshal(fx.live)
	if _, err := b.ApplyFormPrivileged(fx.aria, form.Build(form.Snapshot{}, map[string]json.RawMessage{StudiesKey: list}, []string{form.StudyKeysKey})); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Applied = slices.DeleteFunc(f.Applied, func(n string) bool { return n == "studies-keyed" })
	f.LibrettosOut = false
	if err := writeSchema(dir, f); err != nil {
		t.Fatal(err)
	}

	b, err = NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	snap, err := b.FormState(fx.aria)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string(nil), fx.live...)
	slices.Sort(want)
	if got := form.Studies(snap); !slices.Equal(got, want) {
		t.Fatalf("studies after open = %v, want %v", got, want)
	}
	for _, src := range fx.live {
		if got := studiers(b, src); !slices.Contains(got, bare(fx.aria)) {
			t.Fatalf("%s: the fold dropped a study the bound form still declares (studiers %v)", src, got)
		}
	}
}

// A released form runs every transform again, whatever the store wrote down
// as done.
func TestAFormMigrationDoesNothingOnAFormItAlreadyChanged(t *testing.T) {
	old := form.Build(form.Snapshot{}, map[string]json.RawMessage{
		form.StudiesKey: json.RawMessage(`["@0123abcd"]`),
		form.GrantsKey:  json.RawMessage(`["read:*"]`),
	}, nil)
	once := form.Snapshot{}.Apply(old)
	transforms := []form.FormTransform{func(s form.Snapshot) (form.Patch, string) { return form.MigrateRuntimeNames(s), "" }}
	for _, m := range formMigrations {
		transforms = append(transforms, m.Transform)
	}
	for _, change := range transforms {
		p, _ := change(once)
		once = once.Apply(p)
	}
	for i, change := range transforms {
		if p, note := change(once); !p.IsIdentity() || note != "" {
			t.Fatalf("transform %d changes a form that has been changed: %+v %q", i, p, note)
		}
	}
}

// Read as none, the reconcile would take every entry of the figaro away, and
// a study written into the old shape would be answered and never declared.
func TestStudiesInAnOlderShapeCountAsUnreadNotAsNone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		old    func(src string) map[string]json.RawMessage
		remove []string
		stays  bool
	}{
		{"a list of ids", func(src string) map[string]json.RawMessage {
			return map[string]json.RawMessage{form.StudiesKey: json.RawMessage(`["` + src + `"]`)}
		}, nil, false},
		{"a list of ids at the old name", func(src string) map[string]json.RawMessage {
			return map[string]json.RawMessage{"system.studies": json.RawMessage(`["` + src + `"]`)}
		}, []string{form.StudiesKey}, false},
		{"ids as an object, their keys as a list", func(src string) map[string]json.RawMessage {
			return map[string]json.RawMessage{form.StudyKeysKey: json.RawMessage(`{"` + src + `":["brief"]}`)}
		}, nil, false},
		{"keys that no transform reads", func(string) map[string]json.RawMessage {
			return map[string]json.RawMessage{form.StudyKeysKey: json.RawMessage(`7`)}
		}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, src, w := racingStudyDelete(t)
			other, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "another"}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := be.StudyForm(w, src, nil); err != nil {
				t.Fatal(err)
			}
			at, err := be.FormAt(w)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := be.ApplyFormPrivileged(w, form.Build(at.Snapshot, tc.old(src), tc.remove)); err != nil {
				t.Fatal(err)
			}
			before, err := be.FormAt(w)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := be.StudyForm(w, other, nil); !errors.Is(err, form.ErrStudiesUnread) {
				t.Errorf("a study: %v, want it refused", err)
			}
			if _, err := be.StudyForms(w, []StudySpec{{Form: other}}); !errors.Is(err, form.ErrStudiesUnread) {
				t.Errorf("a batch: %v, want it refused", err)
			}
			if _, err := be.DropForm(w, src); !errors.Is(err, form.ErrStudiesUnread) {
				t.Errorf("a drop: %v, want it refused", err)
			}
			if after, err := be.FormAt(w); err != nil || after.Version != before.Version {
				t.Errorf("a refused study or drop wrote the bound form (%v)", err)
			}
			if _, held := startOf(be, other, w); held {
				t.Error("a refused study registered")
			}
			be.ReconcileStudyIndex()
			if e, held, err := be.studyEntry(src, w); err != nil || !held || e.Dropped {
				t.Fatalf("a pass took the entry of a studier whose studies it cannot read: %+v held %v (%v)", e, held, err)
			}
			of, err := be.StudiedBy(w)
			if tc.stays {
				if !errors.Is(err, form.ErrStudiesUnread) {
					t.Fatalf("studies no transform reads are answered as %v (%v)", of, err)
				}
				return
			}
			if err != nil || !slices.Contains(of, src) {
				t.Fatalf("after the pass the figaro studies %v (%v), want %s", of, err, src)
			}
			if _, err := be.StudyForm(w, other, nil); err != nil {
				t.Fatalf("after the pass a study is refused: %v", err)
			}
		})
	}
}

type refusingLog struct{ *xwalFormLog }

func (refusingLog) AppendPatch([]byte) (uint64, error) { return 0, errors.New("EIO") }

// The step is written down as done for all: a form the disk would not take
// may not be passed over like a damaged one.
func TestAMigrationTheDiskRefusedStopsTheOpen(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	listed := map[string]json.RawMessage{form.StudiesKey: json.RawMessage(`["` + src + `"]`)}
	if _, err := be.ApplyFormPrivileged(w, form.Build(form.Snapshot{}, listed, nil)); err != nil {
		t.Fatal(err)
	}
	be.dropForm(w)
	f, err := OpenForm(refusingLog{&xwalFormLog{backend: be, ariaID: w}})
	if err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	be.forms[w] = f
	be.mu.Unlock()
	_, err = be.migrateOneForm(w, string(kindConversation), formMigrations)
	if !errors.Is(err, errNotWritten) || passOver("row", w, err) == nil {
		t.Fatalf("a migration the disk refused: %v, want it to stop the open", err)
	}
}

func TestAMigrationOfAStoreThatCannotBeReadStopsTheOpen(t *testing.T) {
	be, _, w := racingStudyDelete(t)
	be.dropForm(w)
	be.closed.Store(true)
	_, err := be.migrateOneForm(w, string(kindConversation), formMigrations)
	be.closed.Store(false)
	if passOver("row", w, err) == nil {
		t.Fatalf("a form the store could not open is noted as one damaged form (%v), and the step is written down as done", err)
	}
}

// Who studies a figaro's board is not told what a migration writes there, now
// or after the next start, and is told a true change that follows at once.
func TestNobodyIsToldWhatAFormMigrationWrites(t *testing.T) {
	root := t.TempDir()
	be := openStore(t, root)
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "b"}))
	if err != nil {
		t.Fatal(err)
	}
	board := newWatchers(t, be, 1)[0]
	list, _ := json.Marshal([]string{src})
	at, err := be.ApplyFormPrivileged(board, form.Build(form.Snapshot{}, map[string]json.RawMessage{StudiesKey: list}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(root)
	if err != nil {
		t.Fatal(err)
	}
	f.Applied = slices.DeleteFunc(f.Applied, func(n string) bool { return n == "studies-keyed" })
	if err := writeSchema(root, f); err != nil {
		t.Fatal(err)
	}
	told := func(be *XwalBackend) []string {
		t.Helper()
		s, err := be.Studied(board)
		if err != nil {
			t.Fatal(err)
		}
		if s.Version() <= at {
			t.Fatalf("the board stands at %d, no migration wrote behind %d", s.Version(), at)
		}
		ps, err := s.PatchesBetween(at, s.Version())
		if err != nil {
			t.Fatal(err)
		}
		keys := []string{}
		for _, p := range ps {
			for _, e := range p.Patch.Entries() {
				keys = append(keys, e.Key)
			}
		}
		return keys
	}

	be = openStore(t, root)
	if got := told(be); len(got) != 0 {
		t.Errorf("behind the migration a studier is told %v", got)
	}
	if _, err := be.ApplyForm(board, setPatch(map[string]string{"mantra": "on"})); err != nil {
		t.Fatal(err)
	}
	if got := told(be); !slices.Equal(got, []string{"mantra"}) {
		t.Errorf("after a true change a studier is told %v", got)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	be = openStore(t, root)
	defer be.Close()
	if got := told(be); !slices.Equal(got, []string{"mantra"}) {
		t.Errorf("after the next start a studier is told %v", got)
	}
}

// What a migration wrote is known by the version this node wrote down, and even
// there only the keys it reshapes are left out: no name a caller gives itself,
// no patch and no record from another node can write unheard.
func TestNoRecordFromOutsideIsUnheard(t *testing.T) {
	root := t.TempDir()
	be := openStore(t, root)
	src, at, err := be.CreateForm("", setPatch(map[string]string{"brief": "b"}))
	if err != nil {
		t.Fatal(err)
	}
	origins := []Origin{SystemPrincipal("form-migration"), SystemPrincipal("migrated"), {Principal: "migrated", Client: "migrated", Seq: 1, Aria: "migrated", Roles: []string{"migrated"}}}
	for i, origin := range origins {
		patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{"migrated": json.RawMessage(strconv.Itoa(i)), "rename": json.RawMessage("true")}, nil)
		if _, err := be.ApplyFormWrite(src, FormWrite{Patch: patch, Origin: origin}); err != nil {
			t.Fatal(err)
		}
	}
	heard := func(be *XwalBackend, want int, when string) {
		t.Helper()
		s, err := be.Studied(src)
		if err != nil {
			t.Fatal(err)
		}
		if ps, err := s.PatchesBetween(at, s.Version()); err != nil || len(ps) != want {
			t.Fatalf("%s a studier hears %d of %d writes: %v", when, len(ps), want, err)
		}
	}
	heard(be, len(origins), "here")
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONSynced(migratedPath(root), map[string]uint64{src: at + 1}); err != nil {
		t.Fatal(err)
	}
	be = openStore(t, root)
	defer be.Close()
	heard(be, len(origins), "a true change at the very version of a migration:")
}
