package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/formguard"
)

type keptMemLog struct {
	*MemFormLog
	ps       PresentStore
	failSync bool
}

func (l *keptMemLog) PresentStore() PresentStore { return l.ps }

func (l *keptMemLog) SyncThrough(index uint64) error {
	if l.failSync {
		return errors.New("disk full")
	}
	return l.MemFormLog.SyncThrough(index)
}

type faultyPresent struct {
	inner      *presentFile
	failStage  bool
	skipCommit bool
	stages     int
}

func (p *faultyPresent) Load() (form.Snapshot, uint64, error) { return p.inner.Load() }

func (p *faultyPresent) Stage(snap form.Snapshot, version uint64) error {
	p.stages++
	if p.failStage {
		return errors.New("disk full")
	}
	return p.inner.Stage(snap, version)
}

func (p *faultyPresent) Commit(version uint64) error {
	if p.skipCommit {
		return errors.New("crashed before the rename")
	}
	return p.inner.Commit(version)
}

func TestPresentStateIsKeptByItsStore(t *testing.T) {
	cases := []struct {
		name         string
		seed         []map[string]string
		fault        string
		batch        []presentWriteRow
		wantErr      error
		wantStages   int
		wantPresent  map[string]string
		wantAbsent   []string
		wantPVersion uint64
		wantRecords  uint64
	}{
		{name: "a present write is staged once and committed; a reopen loads it",
			batch:       []presentWriteRow{{set: map[string]string{"studier.a": `{"from":1}`}}, {set: map[string]string{"studier.b": `{"from":2}`}}},
			wantStages:  1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`, "studier.b": `{"from":2}`}, wantPVersion: 1},
		{name: "a batch that changes no present state stages nothing",
			seed:        []map[string]string{{"studier.a": `{"from":1}`}},
			batch:       []presentWriteRow{{patch: map[string]string{"name": `"x"`}}, {set: map[string]string{"studier.a": `{"from":1}`}}},
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantPVersion: 1, wantRecords: 1},
		{name: "the present version goes on from the one a reopen loaded",
			seed:        []map[string]string{{"studier.a": `{"from":1}`}, {"studier.b": `{"from":1}`}},
			batch:       []presentWriteRow{{remove: []string{"studier.a"}}},
			wantStages:  1,
			wantPresent: map[string]string{"studier.b": `{"from":1}`}, wantAbsent: []string{"studier.a"}, wantPVersion: 3},
		{name: "a failed stage answers every write of the batch and keeps neither record nor state",
			seed:    []map[string]string{{"studier.a": `{"from":1}`}},
			fault:   "stage",
			batch:   []presentWriteRow{{set: map[string]string{"studier.b": `{"from":2}`}}, {patch: map[string]string{"name": `"x"`}}, {set: map[string]string{"studier.c": `{"from":3}`}}},
			wantErr: ErrFormUnavailable, wantStages: 1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantAbsent: []string{"studier.b", "studier.c"}, wantPVersion: 1},
		{name: "a crash after the stage, before the rename, leaves the committed state",
			seed:    []map[string]string{{"studier.a": `{"from":1}`}},
			fault:   "commit",
			batch:   []presentWriteRow{{set: map[string]string{"studier.a": `{"from":1,"dropped":true}`}}, {patch: map[string]string{"name": `"x"`}}},
			wantErr: ErrFormUnavailable, wantStages: 1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantPVersion: 1},
		{name: "a failed sync of the records leaves the present state uncommitted",
			seed:    []map[string]string{{"studier.a": `{"from":1}`}},
			fault:   "sync",
			batch:   []presentWriteRow{{patch: map[string]string{"name": `"x"`}, set: map[string]string{"studier.b": `{"from":2}`}}},
			wantErr: ErrFormUnavailable, wantStages: 1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantAbsent: []string{"studier.b"}, wantPVersion: 1},
		{name: "a guard refused in a batch spares the rest, which is kept",
			seed:        []map[string]string{{"studier.a": `{"from":1}`}},
			batch:       []presentWriteRow{{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Absent: true}}, want: formguard.ErrGuard}, {set: map[string]string{"studier.b": `{"from":2}`}}},
			wantStages:  1,
			wantPresent: map[string]string{"studier.a": `{"from":1}`, "studier.b": `{"from":2}`}, wantAbsent: []string{"x"}, wantPVersion: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "_studiers", "abc.json")
			open := func(fault string) (*Form, *faultyPresent) {
				ps := &faultyPresent{inner: &presentFile{path: path}, failStage: fault == "stage", skipCommit: fault == "commit"}
				f, err := OpenForm(&keptMemLog{MemFormLog: &MemFormLog{}, ps: ps, failSync: fault == "sync"})
				if err != nil {
					t.Fatal(err)
				}
				return f, ps
			}
			for _, kv := range tc.seed {
				f, _ := open("")
				at, _ := f.Present()
				if _, err := f.ApplyWrite(FormWrite{Present: form.Build(at, rawValues(kv), nil)}); err != nil {
					t.Fatal(err)
				}
				f.Close()
			}
			f, ps := open(tc.fault)
			defer f.Close()
			start, _ := f.Present()
			writes := make([]*formWrite, len(tc.batch))
			for i, row := range tc.batch {
				present := form.Build(start, rawValues(row.set), row.remove)
				writes[i] = &formWrite{patch: presentPatch(row.patch), present: present, guards: row.guards}
			}
			f.runBatch(writes)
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
			if got := f.Read().Version; got != tc.wantRecords {
				t.Fatalf("patched version %d, want %d", got, tc.wantRecords)
			}
			published, pv := f.Present()
			reopened, _ := open("")
			defer reopened.Close()
			again, rv := reopened.Present()
			for _, got := range []struct {
				what    string
				snap    form.Snapshot
				version uint64
			}{{"published", published, pv}, {"reopened", again, rv}} {
				for k, v := range tc.wantPresent {
					raw, ok := got.snap.Get(k)
					if !ok || !formguard.SameJSON(raw, json.RawMessage(v)) {
						t.Fatalf("%s present %s = %s (held %v), want %s", got.what, k, raw, ok, v)
					}
				}
				for _, k := range tc.wantAbsent {
					if _, ok := got.snap.Get(k); ok {
						t.Fatalf("%s present %s is held, want absent", got.what, k)
					}
				}
				if got.version != tc.wantPVersion {
					t.Fatalf("%s present version %d, want %d", got.what, got.version, tc.wantPVersion)
				}
			}
			if _, err := os.Stat(path); tc.wantPVersion == 0 && err == nil {
				t.Fatalf("a present file was written for a form that never held present state")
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
