package store

import (
	"encoding/json"
	"errors"
	"slices"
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
