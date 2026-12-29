package xwal

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/figwal/disk"
)

type mapMerger struct {
	state []byte
	run   MapPatch
}

func (m *mapMerger) Pass(patch []byte) (err error) {
	m.state, err = foldMap(m.state, [][]byte{patch})
	return err
}

func (m *mapMerger) Add(patch []byte) error {
	var p MapPatch
	if err := json.Unmarshal(patch, &p); err != nil {
		return err
	}
	m.run.Set = append(m.run.Set, p.Set...)
	return m.Pass(patch)
}

func (m *mapMerger) Net() ([]byte, error) {
	run := m.run
	m.run = MapPatch{}
	return json.Marshal(run)
}

func newMergeFixture(t *testing.T) *retainFixture {
	t.Helper()
	fx := newRetainFixture(t)
	r := fx.f.cfg.Registry[MapReducerName]
	r.Merge = func(state []byte) (PatchMerger, error) { return &mapMerger{state: state}, nil }
	fx.f.cfg.Registry[MapReducerName] = r
	return fx
}

func (fx *retainFixture) repatch(count int) uint64 {
	fx.t.Helper()
	var idx uint64
	for range count {
		fx.n = (fx.n + 1) % 2
		idx = fx.patch(1)
		fx.n--
	}
	return idx
}

// A fork born between the plan and the swap may start at a version the plan
// folds away: the swap reads the pins again and is not made.
func TestAForkBornWhileASegmentIsMergedKeepsItsStart(t *testing.T) {
	fx := newMergeFixture(t)
	fx.repatch(40)
	want, err := fx.stateOf(fx.form, 2)
	if err != nil {
		t.Fatal(err)
	}
	late := ""
	fx.f.testCutStep = func() {
		if late != "" {
			return
		}
		late = "late"
		dir := filepath.Join(fx.dir, "chalkboard", late)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".fork"), []byte("base=3\n"), 0o644); err != nil {
			t.Error(err)
		}
		fx.f.idx.SpawnFlat(fx.formNode(), late, "tlate", "conversation")
	}
	r, err := fx.f.MergeSealed(fx.formNode(), "chalkboard", MergeOptions{})
	if err != nil || r.Segments != 0 {
		t.Fatalf("merged %+v, %v under a fork born meanwhile", r, err)
	}
	if got, err := fx.stateOf(fx.form, 2); late == "" || err != nil || got != want {
		t.Fatalf("the late fork's start reads %.40q, %v; want %.40q", got, err, want)
	}
	if r, err = fx.f.MergeSealed(fx.formNode(), "chalkboard", MergeOptions{}); err != nil || r.Segments == 0 {
		t.Fatalf("control: nothing merged with the fork in sight: %+v, %v", r, err)
	}
	if got, err := fx.stateOf(fx.form, 2); err != nil || got != want {
		t.Fatalf("after the merge the late fork's start reads %.40q, %v; want %.40q", got, err, want)
	}
	if _, err := fx.stateOf(fx.form, 1); !errors.Is(err, disk.ErrCompacted) && err != nil {
		t.Fatalf("a version nobody holds: %v", err)
	}
}

// A detach that died half way compares the copy it left with a fresh one, so
// its source must not change in between.
func TestAFormWithAHalfCopiedForkIsNotMerged(t *testing.T) {
	fx := newMergeFixture(t)
	fx.repatch(10)
	child := fx.birth()
	node, _ := fx.f.idx.Head(string(child))
	fx.repatch(30)
	dir := filepath.Join(fx.dir, "chalkboard", fsName(node))
	if err := os.WriteFile(filepath.Join(dir, "00000000000000000001.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r, err := fx.f.MergeSealed(fx.formNode(), "chalkboard", MergeOptions{}); err != nil || r.Segments != 0 {
		t.Fatalf("merged %+v, %v", r, err)
	}
}
