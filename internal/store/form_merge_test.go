package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/disk"
	"github.com/jack-work/figaro/internal/arialog"
)

const mergeSegment = 64 << 10

type mergeFixture struct {
	t     *testing.T
	root  string
	b     *XwalBackend
	id    string
	n     int
	state map[uint64]string
}

func newMergeFixture(t *testing.T) *mergeFixture {
	t.Helper()
	fx := &mergeFixture{t: t, root: filepath.Join(t.TempDir(), "arias"), state: map[uint64]string{}}
	fx.open()
	t.Cleanup(func() { fx.b.Close() })
	id, _, err := fx.b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"seed": json.RawMessage(`0`)}, nil))
	require.NoError(t, err)
	fx.id = id
	return fx
}

func (fx *mergeFixture) open() {
	fx.t.Helper()
	b, err := NewXwalBackend(fx.root, mergeSegment)
	require.NoError(fx.t, err)
	fx.b = b
}

func (fx *mergeFixture) reopen() {
	fx.t.Helper()
	require.NoError(fx.t, fx.b.Close())
	fx.open()
}

func (fx *mergeFixture) patch(n int) uint64 {
	fx.t.Helper()
	pad := strings.Repeat("y", 1500)
	f, err := fx.b.form(fx.id)
	require.NoError(fx.t, err)
	snap, _ := f.Snapshot()
	var last Ticket
	for range n {
		fx.n++
		set := map[string]json.RawMessage{
			"big":                            json.RawMessage(fmt.Sprintf(`"%d-%s"`, fx.n, pad)),
			fmt.Sprintf("queue.t%d", fx.n%7): json.RawMessage(fmt.Sprintf(`{"state":"s%d","deep":{"a":%d}}`, fx.n, fx.n)),
			"list":                           json.RawMessage(fmt.Sprintf(`[%d,"x",{"y":%d}]`, fx.n, fx.n%3)),
		}
		var remove []string
		if fx.n%5 == 0 {
			remove = []string{fmt.Sprintf("queue.t%d", (fx.n+3)%7)}
		}
		if fx.n%11 == 0 {
			set["empty"] = json.RawMessage(`{}`)
		} else if snap.Has("empty") {
			remove = append(remove, "empty")
		}
		p := form.Build(snap, set, remove)
		snap = snap.Apply(p)
		last, err = f.SubmitWrite(FormWrite{
			Patch:  p,
			Origin: Origin{Principal: "gluck", Client: fmt.Sprintf("c%d", fx.n%3), Seq: uint64(fx.n)},
		})
		require.NoError(fx.t, err)
	}
	r, err := f.AwaitWrite(context.Background(), last)
	require.NoError(fx.t, err)
	fx.b.store.FlushSyncs()
	return r.Version
}

func (fx *mergeFixture) rawAt(v uint64) (string, error) {
	x, err := fx.b.store.openNode(fx.id)
	require.NoError(fx.t, err)
	defer x.Close()
	raw, err := x.StateAt(chanForm, v)
	return string(raw), err
}

func (fx *mergeFixture) note(versions ...uint64) {
	fx.t.Helper()
	for _, v := range versions {
		raw, err := fx.rawAt(v)
		require.NoError(fx.t, err)
		fx.state[v] = raw
	}
}

func (fx *mergeFixture) check(when string) {
	fx.t.Helper()
	for v, want := range fx.state {
		got, err := fx.rawAt(v)
		require.NoError(fx.t, err, "%s: version %d", when, v)
		require.Equal(fx.t, want, got, "%s: version %d", when, v)
	}
}

func (fx *mergeFixture) merge() FormMerge {
	fx.t.Helper()
	fx.b.ReconcileStudyIndex()
	out, err := fx.b.MergeForms(context.Background(), false, 0)
	require.NoError(fx.t, err)
	if len(out) == 0 {
		return FormMerge{}
	}
	require.Len(fx.t, out, 1)
	return out[0]
}

func (fx *mergeFixture) segments() []uint64 {
	fx.t.Helper()
	x, err := fx.b.store.openNode(fx.id)
	require.NoError(fx.t, err)
	defer x.Close()
	var bases []uint64
	_, last, _ := x.ChannelBounds(chanForm)
	for v := last; v > 0; {
		_, base, err := x.SegmentHeaderAt(chanForm, v)
		require.NoError(fx.t, err)
		bases = append(bases, base)
		v = base - 1
	}
	slices.Reverse(bases)
	return bases
}

func (fx *mergeFixture) studier() (aria string, show func() (version, lt uint64)) {
	fx.t.Helper()
	aria, _, err := fx.b.ForkWith("", 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{"mine": json.RawMessage(`1`)}, nil))
	require.NoError(fx.t, err)
	decl, err := fx.b.StudyForm(aria, fx.id, nil)
	require.NoError(fx.t, err)
	fx.b.SetObservedForms(aria, decl.Studies)
	log, err := fx.b.OpenFigIR(aria)
	require.NoError(fx.t, err)
	return aria, func() (uint64, uint64) {
		fx.t.Helper()
		e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleOutput}})
		require.NoError(fx.t, err)
		require.NotZero(fx.t, e.StudyVersions[fx.id])
		return e.StudyVersions[fx.id], e.LT
	}
}

// Whatever holds a version keeps the state at it, byte for byte with the
// sequence table; what lies between two of them answers as compacted.
func TestAMergeKeepsTheStateAtEveryVersionSomebodyHolds(t *testing.T) {
	for name, hold := range map[string]func(t *testing.T, fx *mergeFixture) (held []uint64){
		"nobody": func(t *testing.T, fx *mergeFixture) []uint64 { return nil },
		"a fork": func(t *testing.T, fx *mergeFixture) []uint64 {
			_, born := bear(t, fx.b, fx.id)
			return []uint64{born.pin}
		},
		"a studier and what it was shown last": func(t *testing.T, fx *mergeFixture) []uint64 {
			aria, show := fx.studier()
			first, _ := show()
			fx.patch(5)
			_, lt := show()
			fx.patch(5)
			shown, rowed := show()
			require.NoError(t, fx.b.PutStudyRow(aria, lt, json.RawMessage(`{}`)))
			require.NoError(t, fx.b.PutStudyRow(aria, rowed, json.RawMessage(`{}`)))
			fx.patch(5)
			unrowed, _ := show()
			return []uint64{first, shown, unrowed}
		},
		"a mark": func(t *testing.T, fx *mergeFixture) []uint64 {
			checkpointEvery(t, 64, 2)
			fx.patch(70)
			settleCheckpoints(t, fx.b, fx.id)
			snap, err := fx.b.FormState(fx.id)
			require.NoError(t, err)
			marks := slices.Collect(maps.Keys(MarksOf(snap)))
			require.NotEmpty(t, marks)
			SetCheckpointDefaults(0, 0, 2)
			return marks
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newMergeFixture(t)
			fx.patch(55)
			held := hold(t, fx)
			head := fx.patch(150)
			segs := fx.segments()
			require.Greater(t, len(segs), 4)
			detail := segs[len(segs)-2]
			fx.note(append(held, head, detail, detail-1)...)

			m := fx.merge()
			require.Positive(t, m.Segments)
			require.Positive(t, m.Bytes)
			lost := 0
			for v := uint64(1); v < detail; v++ {
				_, err := fx.rawAt(v)
				if slices.Contains(held, v) {
					require.NoError(t, err)
				} else if err != nil {
					require.ErrorIs(t, err, disk.ErrCompacted)
					lost++
				}
			}
			require.Greater(t, lost, int(detail)/2)
			fx.check("merged")
			require.Zero(t, fx.merge().Segments, "a second pass found something to merge")
			fx.reopen()
			fx.check("reopened")
			left := fx.segments()
			require.Subset(t, segs, left)
			require.LessOrEqual(t, len(left), len(held)+4, "more files than the root's, one for each held version and one before them, the newest closed and the open one")
			fx.patch(3)
			fx.check("written to again")

			f, err := fx.b.form(fx.id)
			require.NoError(t, err)
			_, err = f.PatchesBetween(1, 20)
			require.ErrorIs(t, err, ErrBelowFloor)
			ps, err := f.PatchesBetween(detail, head)
			require.NoError(t, err)
			require.Len(t, ps, int(head-detail))
		})
	}
}

func TestWhatAFormsHistoryPolicyLetsAMergeTake(t *testing.T) {
	for name, tc := range map[string]struct {
		set    map[string]string
		merges bool
	}{
		"nothing set":    {merges: true},
		"studied":        {set: map[string]string{KeyHistory: `"studied"`}, merges: true},
		"full":           {set: map[string]string{KeyHistory: `"full"`}},
		"retention none": {set: map[string]string{KeyRetentionMode: `"none"`}},
		"the last 1000":  {set: map[string]string{KeyHistory: `"last:1000"`}},
		"the last 40":    {set: map[string]string{KeyHistory: `"last:40"`}, merges: true},
		"kept for a day": {set: map[string]string{KeyRetentionKeep: `"24h"`}},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newMergeFixture(t)
			set := map[string]json.RawMessage{}
			for k, v := range tc.set {
				set[k] = json.RawMessage(v)
			}
			if len(set) > 0 {
				_, err := fx.b.ApplyFormPrivileged(fx.id, form.Build(form.Snapshot{}, set, nil))
				require.NoError(t, err)
			}
			fx.patch(150)
			planned, err := fx.b.MergeForms(context.Background(), true, 0)
			require.NoError(t, err)
			require.Equal(t, tc.merges, len(planned) > 0, "the dry run")
			require.Equal(t, foldedGeneration, generationOf(t, fx.root), "a dry run raised the store generation")
			require.Equal(t, tc.merges, fx.merge().Segments > 0)
			want := foldedGeneration
			if tc.merges {
				want = mergedGeneration
			}
			require.Equal(t, want, generationOf(t, fx.root))
		})
	}
}

// A form at a studier nobody can read, or one that is owed everything, is
// left alone.
func TestAFormIsNotMergedUnderAStudierOwedEverything(t *testing.T) {
	fx := newMergeFixture(t)
	fx.patch(150)
	aria, _ := fx.studier()
	require.NoError(t, fx.b.putStudyEntry(fx.id, aria, StudyEntry{}))
	require.Zero(t, fx.merge().Segments)
	require.NoError(t, fx.b.putStudyEntry(fx.id, aria, StudyEntry{From: 5}))
	require.Positive(t, fx.merge().Segments, "control")
}

// The store is copied as it lies at each step, which is what a kill leaves.
func TestAKillAtAnyStepOfAMergeLeavesEveryHeldState(t *testing.T) {
	fx := newMergeFixture(t)
	fx.patch(40)
	kids := map[string]bornAt{}
	child, born := bear(t, fx.b, fx.id)
	kids[child] = born
	head := fx.patch(110)
	fx.note(born.pin, head)
	killed := map[string]string{}
	stop := disk.ObserveMergeSteps(func(_, step string) {
		if _, seen := killed[step]; seen {
			return
		}
		killed[step] = filepath.Join(t.TempDir(), "arias")
		copyTree(t, fx.root, killed[step])
	})
	require.Greater(t, fx.merge().Segments, 1)
	stop()
	for _, step := range []string{"created", "written", "synced", "renamed over a joined run", "joined segment removed", "renamed", "dir synced"} {
		t.Run(step, func(t *testing.T) {
			root, ok := killed[step]
			require.True(t, ok, "the merge never reached this step")
			left := &mergeFixture{t: t, root: root, id: fx.id, state: fx.state}
			left.open()
			defer func() { left.b.Close() }()
			left.check("after the kill")
			checkChildren(t, left.b, kids, "after the kill")
			require.Positive(t, left.merge().Segments)
			left.reopen()
			left.check("merged after the kill")
			checkChildren(t, left.b, kids, "merged after the kill")
			tmp, err := filepath.Glob(filepath.Join(root, chanForm, "*", "*.merge"))
			require.NoError(t, err)
			require.Empty(t, tmp, "a half-written file is left")
		})
	}
}

func TestReadersDuringAMergeSeeTheirStates(t *testing.T) {
	fx := newMergeFixture(t)
	fx.patch(40)
	child, born := bear(t, fx.b, fx.id)
	head := fx.patch(150)
	fx.note(born.pin, head)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	fault := make(chan error, 8)
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for v, want := range fx.state {
					if got, err := fx.rawAt(v); err != nil || got != want {
						fault <- fmt.Errorf("version %d: %w", v, errors.Join(err, errors.New("another state")))
						return
					}
				}
				if at, err := fx.b.FormStateAt(child, born.pin); err != nil || snapJSON(t, at) != born.at {
					fault <- fmt.Errorf("the fork's start: %w", errors.Join(err, errors.New("another state")))
					return
				}
			}
		})
	}
	require.Positive(t, fx.merge().Segments)
	close(stop)
	wg.Wait()
	select {
	case err := <-fault:
		t.Fatal(err)
	default:
	}
}

func TestACopyOfAMergedPrefixReadsAsItsSource(t *testing.T) {
	fx := newMergeFixture(t)
	fx.patch(100)
	child, born := bear(t, fx.b, fx.id)
	fx.patch(100)
	require.Positive(t, fx.merge().Segments)
	node, ok := fx.b.store.trunks.HeadNode(child)
	require.True(t, ok)
	require.NoError(t, fx.b.store.trunks.Detach(node))
	kids := map[string]bornAt{child: born}
	checkChildren(t, fx.b, kids, "detached")
	fx.reopen()
	checkChildren(t, fx.b, kids, "detached and reopened")
}

func TestTheLogOfAMergedFormTellsWhatEachRecordStandsFor(t *testing.T) {
	fx := newMergeFixture(t)
	fx.patch(3)
	_, born := bear(t, fx.b, fx.id)
	head := fx.patch(150)
	require.Positive(t, fx.merge().Segments)
	page, err := fx.b.FormLog(fx.id, FormLogQuery{})
	require.NoError(t, err)
	next := page.Records[0].Version - page.Records[0].Merged + 1
	require.LessOrEqual(t, next, uint64(2), "the birth")
	merged := 0
	for _, r := range page.Records {
		span := max(r.Merged, 1)
		require.Equal(t, next+span-1, r.Version)
		next = r.Version + 1
		if r.Merged > 0 {
			merged++
			if r.Version > born.pin {
				require.Equal(t, "gluck", r.Origin.Principal, "one writer wrote them all")
			}
		}
	}
	require.Equal(t, head+1, next)
	require.Positive(t, merged)
}

// Without the last watermark a form is replayed from its records, and a run
// among them leads to the same state.
func TestAMergedFormIsReplayedWholeWithoutItsWatermark(t *testing.T) {
	fx := newMergeFixture(t)
	head := fx.patch(150)
	require.Positive(t, fx.merge().Segments)
	want, err := fx.b.FormState(fx.id)
	require.NoError(t, err)
	node, _ := fx.b.store.trunks.HeadNode(fx.id)
	require.NoError(t, fx.b.Close())
	require.NoError(t, os.RemoveAll(checkpointDirOf(fx.root, fx.id)))
	spoilLastHeader(t, filepath.Join(fx.root, chanForm, node))
	fx.open()
	at, err := fx.b.FormAt(fx.id)
	require.NoError(t, err)
	require.Equal(t, head, at.Version)
	require.Equal(t, snapJSON(t, want), snapJSON(t, at.Snapshot))
}
