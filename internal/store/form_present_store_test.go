package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/actor"
	"github.com/jack-work/figaro/internal/formguard"
)

type keptMemLog struct {
	*MemFormLog
	ps       PresentStore
	failSync bool
	syncs    int
}

func (l *keptMemLog) PresentStore() PresentStore { return l.ps }

func (l *keptMemLog) SyncThrough(index uint64) error {
	l.syncs++
	if l.failSync {
		return errors.New("disk full")
	}
	return l.MemFormLog.SyncThrough(index)
}

type faultyPresent struct {
	inner      *presentFile
	failStage  bool
	failCommit bool
	stages     int
}

func (p *faultyPresent) Load() (form.Snapshot, uint64, error) { return p.inner.Load() }

func (p *faultyPresent) Unsynced() bool { return p.inner.Unsynced() }

func (p *faultyPresent) Moved() bool { return p.inner.Moved() }

func (p *faultyPresent) Stage(c PresentChange) (bool, error) {
	p.stages++
	if p.failStage {
		return false, errors.New("disk full")
	}
	return p.inner.Stage(c)
}

func (p *faultyPresent) Write(version uint64) error { return p.inner.Write(version) }

func (p *faultyPresent) Sync() func() error { return p.inner.Sync() }

func (p *faultyPresent) Synced(err error) { p.inner.Synced(err) }

func (p *faultyPresent) Commit(version uint64) error {
	if p.failCommit {
		return errors.New("crashed before the sidecar sync")
	}
	return p.inner.Commit(version)
}

func (p *faultyPresent) Reset(snap form.Snapshot, version uint64) error {
	return p.inner.Reset(snap, version)
}

// runInOneBatch has the form's own worker run the writes as one batch and
// waits for every answer. The form must be freshly opened: a batch run beside
// the worker would be a second drainer.
func runInOneBatch(t *testing.T, f *Form, writes []*formWrite) {
	t.Helper()
	first := true
	f.q = actor.NewLazy(formBatch, FormLingerForTest(), func(batch []*formWrite) {
		if first {
			first, batch = false, writes
		}
		f.runBatch(batch)
	})
	f.q.Submit(writes[0])
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, w := range writes {
		if f.Await(ctx, Ticket{w: w}); ctx.Err() != nil {
			t.Fatal("a write of the batch was never answered")
		}
	}
}

type presentRow struct {
	set    map[string]string
	remove []string
	patch  map[string]string
	guards []formguard.Guard
	want   error
}

func TestPresentStateIsKeptByItsStore(t *testing.T) {
	cases := []struct {
		name         string
		seed         []map[string]string
		fault        string
		batch        []presentRow
		wantErr      error
		wantStages   int
		wantSyncs    int
		wantPresent  map[string]string
		wantAbsent   []string
		wantPVersion uint64
	}{
		{name: "a present write is staged once and committed; a reopen loads it",
			batch:       []presentRow{{set: map[string]string{"studier.a": `{"from":1}`}}, {set: map[string]string{"studier.b": `{"from":2}`}}},
			wantStages:  1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`, "studier.b": `{"from":2}`}, wantPVersion: 1},
		{name: "a present-only batch syncs only the sidecar, never the form's channel",
			seed:       []map[string]string{{"studier.a": `{"from":1}`}},
			batch:      []presentRow{{set: map[string]string{"studier.b": `{"from":2}`}}},
			wantStages: 1, wantSyncs: 0,
			wantPresent: map[string]string{"studier.a": `{"from":1}`, "studier.b": `{"from":2}`}, wantPVersion: 2},
		{name: "a batch that changes no present state stages nothing",
			seed:        []map[string]string{{"studier.a": `{"from":1}`}},
			batch:       []presentRow{{patch: map[string]string{"name": `"x"`}}, {set: map[string]string{"studier.a": `{"from":1}`}}},
			wantSyncs:   1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantPVersion: 1},
		{name: "the present version goes on from the one a reopen loaded",
			seed:        []map[string]string{{"studier.a": `{"from":1}`}, {"studier.b": `{"from":1}`}},
			batch:       []presentRow{{remove: []string{"studier.a"}}},
			wantStages:  1,
			wantPresent: map[string]string{"studier.b": `{"from":1}`}, wantAbsent: []string{"studier.a"}, wantPVersion: 3},
		{name: "a failed stage answers every write of the batch and keeps neither record nor state",
			seed:    []map[string]string{{"studier.a": `{"from":1}`}},
			fault:   "stage",
			batch:   []presentRow{{set: map[string]string{"studier.b": `{"from":2}`}}, {patch: map[string]string{"name": `"x"`}}, {set: map[string]string{"studier.c": `{"from":3}`}}},
			wantErr: ErrFormUnavailable, wantStages: 1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantAbsent: []string{"studier.b", "studier.c"}, wantPVersion: 1},
		{name: "a crash before the sidecar sync leaves the committed state, and the channel is not synced",
			seed:    []map[string]string{{"studier.a": `{"from":1}`}},
			fault:   "commit",
			batch:   []presentRow{{set: map[string]string{"studier.a": `{"from":1,"dropped":true}`}}, {patch: map[string]string{"name": `"x"`}}},
			wantErr: ErrFormUnavailable, wantStages: 1, wantSyncs: 0,
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantPVersion: 1},
		{name: "a failed channel sync after the sidecar sync takes the sidecar's delta back",
			seed:    []map[string]string{{"studier.a": `{"from":1}`}},
			fault:   "sync",
			batch:   []presentRow{{patch: map[string]string{"name": `"x"`}}, {set: map[string]string{"studier.b": `{"from":2}`}}},
			wantErr: ErrFormUnavailable, wantStages: 1, wantSyncs: 1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantAbsent: []string{"studier.b"}, wantPVersion: 1},
		{name: "a patch and a present change of two writes in one batch: both kept, the sidecar and the channel synced once",
			seed:       []map[string]string{{"studier.a": `{"from":1}`}},
			batch:      []presentRow{{patch: map[string]string{"name": `"x"`}}, {set: map[string]string{"studier.b": `{"from":2}`}}},
			wantStages: 1, wantSyncs: 1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`, "studier.b": `{"from":2}`}, wantPVersion: 2},
		{name: "one write that is both a patch and a present change is refused, the rest of its batch is kept",
			seed:        []map[string]string{{"studier.a": `{"from":1}`}},
			batch:       []presentRow{{patch: map[string]string{"name": `"x"`}, set: map[string]string{"studier.b": `{"from":2}`}, want: ErrPatchedAndPresent}, {set: map[string]string{"studier.c": `{"from":3}`}}},
			wantStages:  1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`, "studier.c": `{"from":3}`}, wantAbsent: []string{"studier.b"}, wantPVersion: 2},
		{name: "a guard refused in a batch spares the rest, which is kept",
			seed:        []map[string]string{{"studier.a": `{"from":1}`}},
			batch:       []presentRow{{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Absent: true}}, want: formguard.ErrGuard}, {set: map[string]string{"studier.b": `{"from":2}`}}},
			wantStages:  1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`, "studier.b": `{"from":2}`}, wantAbsent: []string{"x"}, wantPVersion: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "_studiers", "abc.json")
			open := func(fault string) (*Form, *faultyPresent, *keptMemLog) {
				ps := &faultyPresent{inner: &presentFile{path: path}, failStage: fault == "stage", failCommit: fault == "commit"}
				log := &keptMemLog{MemFormLog: &MemFormLog{}, ps: ps, failSync: fault == "sync"}
				f, err := OpenForm(log)
				if err != nil {
					t.Fatal(err)
				}
				return f, ps, log
			}
			for _, kv := range tc.seed {
				f, _, _ := open("")
				at, _ := f.Present()
				if _, err := f.ApplyWrite(FormWrite{Present: form.Build(at, rawValues(kv), nil)}); err != nil {
					t.Fatal(err)
				}
				f.Close()
			}
			f, ps, log := open(tc.fault)
			defer f.Close()
			start, _ := f.Present()
			writes := make([]*formWrite, len(tc.batch))
			for i, row := range tc.batch {
				present := form.Build(start, rawValues(row.set), row.remove)
				writes[i] = &formWrite{patch: presentPatch(row.patch), present: present, guards: row.guards}
			}
			runInOneBatch(t, f, writes)
			for i, row := range tc.batch {
				want := row.want
				if want == nil {
					want = tc.wantErr
				}
				if got := writes[i].result.err; !errors.Is(got, want) || (want == nil && got != nil) {
					t.Fatalf("write %d: err %v, want %v", i, got, want)
				}
			}
			if ps.stages != tc.wantStages {
				t.Fatalf("staged %d times, want %d", ps.stages, tc.wantStages)
			}
			if log.syncs != tc.wantSyncs {
				t.Fatalf("synced the channel %d times, want %d", log.syncs, tc.wantSyncs)
			}
			reopened, _, _ := open("")
			defer reopened.Close()
			again, rv := reopened.Present()
			for k, v := range tc.wantPresent {
				raw, ok := again.Get(k)
				if !ok || !formguard.SameJSON(raw, json.RawMessage(v)) {
					t.Fatalf("reopened present %s = %s (held %v), want %s", k, raw, ok, v)
				}
			}
			for _, k := range tc.wantAbsent {
				if _, ok := again.Get(k); ok {
					t.Fatalf("reopened present %s is held, want absent", k)
				}
			}
			if rv != tc.wantPVersion {
				t.Fatalf("reopened present version %d, want %d", rv, tc.wantPVersion)
			}
		})
	}
}

// A development store may hold lines that name a channel index. No release
// wrote one; they are read like any other.
func TestALineThatNamesAChannelIndexIsReadLikeAnyOther(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_studiers", "abc.json")
	p := &presentFile{path: path}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	delta, err := json.Marshal(form.Build(form.Snapshot{}, rawValues(map[string]string{"studier.a": `{"from":1}`}), nil))
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Appendf(nil, `{"seq":1,"v":1,"at":99,"patch":%s}`, delta)
	line := fmt.Appendf(nil, "%08x %s\n", crc32.ChecksumIEEE(body), body)
	if err := os.WriteFile(p.logPath(), line, 0o600); err != nil {
		t.Fatal(err)
	}
	present, version, err := p.Load()
	if err != nil || version != 1 || !holds(present, "studier.a") {
		t.Fatalf("loaded version %d, held %v, err %v", version, holds(present, "studier.a"), err)
	}
}

func TestThePresentLogIsFoldedAndItsReplayBounded(t *testing.T) {
	cases := []struct {
		name      string
		changes   int
		resetAt   int
		keepLog   bool
		tornTail  bool
		wantLines int
		wantKeys  int
		wantV     uint64
	}{
		{name: "a few changes are lines after the snapshot", changes: 5, wantLines: 5, wantKeys: 5, wantV: 5},
		{name: "the 64th change folds the log into the snapshot", changes: presentCompactEvery, wantLines: 0, wantKeys: presentCompactEvery, wantV: presentCompactEvery},
		{name: "after a fold the lines start again", changes: presentCompactEvery + 3, wantLines: 3, wantKeys: presentCompactEvery + 3, wantV: presentCompactEvery + 3},
		{name: "a reset supersedes the lines it took back, even when a crash left the log untruncated",
			changes: 4, resetAt: 2, keepLog: true, wantLines: 0, wantKeys: 2, wantV: 2},
		{name: "a torn last line is dropped, and the next change is appended after the good lines",
			changes: 3, tornTail: true, wantLines: 4, wantKeys: 4, wantV: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "_studiers", "abc.json")
			p := &presentFile{path: path}
			snap := form.Snapshot{}
			var states []form.Snapshot
			for i := 1; i <= tc.changes; i++ {
				key := studierKey(strings.Repeat("a", i))
				delta := form.Build(snap, map[string]json.RawMessage{key: json.RawMessage(`{"from":1}`)}, nil)
				snap = snap.Apply(delta)
				states = append(states, snap)
				if _, err := p.Stage(PresentChange{Snapshot: snap, Version: uint64(i), Delta: delta}); err != nil {
					t.Fatal(err)
				}
				if err := p.Commit(uint64(i)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.resetAt > 0 {
				before, _ := os.ReadFile(p.logPath())
				if err := p.Reset(states[tc.resetAt-1], uint64(tc.resetAt)); err != nil {
					t.Fatal(err)
				}
				if tc.keepLog {
					if err := os.WriteFile(p.logPath(), before, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.tornTail {
				f, err := os.OpenFile(p.logPath(), os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				f.WriteString(`0badc0de {"seq":99,"v":99,"at":0,"pa`)
				f.Close()
				q := &presentFile{path: path}
				if _, v, err := q.Load(); err != nil || v != uint64(tc.changes) {
					t.Fatalf("a torn tail loaded version %d (%v), want %d", v, err, tc.changes)
				}
				key := studierKey("torn-after")
				delta := form.Build(snap, map[string]json.RawMessage{key: json.RawMessage(`{"from":1}`)}, nil)
				snap = snap.Apply(delta)
				if _, err := q.Stage(PresentChange{Snapshot: snap, Version: uint64(tc.changes + 1), Delta: delta}); err != nil {
					t.Fatal(err)
				}
				if err := q.Commit(uint64(tc.changes + 1)); err != nil {
					t.Fatal(err)
				}
			}
			again := &presentFile{path: path}
			got, v, err := again.Load()
			if err != nil {
				t.Fatal(err)
			}
			ix, _ := studierEntries(got)
			if len(ix.Studiers) != tc.wantKeys || v != tc.wantV {
				t.Fatalf("loaded %d studiers at version %d, want %d at %d", len(ix.Studiers), v, tc.wantKeys, tc.wantV)
			}
			if again.lines != tc.wantLines && !tc.keepLog {
				t.Fatalf("replayed %d lines, want %d", again.lines, tc.wantLines)
			}
			if again.lines >= presentCompactEvery {
				t.Fatalf("replayed %d lines: the bound is %d", again.lines, presentCompactEvery)
			}
		})
	}
}

func rawValues(kv map[string]string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(kv))
	for k, v := range kv {
		out[k] = json.RawMessage(v)
	}
	return out
}
