package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

var errNoSuchSource = errors.New("no such form")

type studierStep struct {
	op    string
	w     int
	from  uint64
	entry StudyEntry
	want  error
}

func TestTheStudierSetIsPresentStateOfTheStudiedForm(t *testing.T) {
	cases := []struct {
		name  string
		steps []studierStep
		want  map[int]StudyEntry
	}{
		{name: "a register adds the studier from where it starts",
			steps: []studierStep{{op: "register", w: 0, from: 3}},
			want:  map[int]StudyEntry{0: {From: 3}}},
		{name: "a second register keeps the first start",
			steps: []studierStep{{op: "register", w: 0, from: 3}, {op: "register", w: 0, from: 1}},
			want:  map[int]StudyEntry{0: {From: 3}}},
		{name: "a register over a dropped entry takes it back from the earlier start",
			steps: []studierStep{{op: "register", w: 0, from: 3}, {op: "drop", w: 0}, {op: "register", w: 0, from: 5}},
			want:  map[int]StudyEntry{0: {From: 3}}},
		{name: "a drop marks the entry and leaves the others",
			steps: []studierStep{{op: "register", w: 0, from: 3}, {op: "register", w: 1, from: 4}, {op: "drop", w: 0}},
			want:  map[int]StudyEntry{0: {From: 3, Dropped: true}, 1: {From: 4}}},
		{name: "a drop or release of a studier never held writes nothing",
			steps: []studierStep{{op: "drop", w: 0}, {op: "release", w: 1}},
			want:  map[int]StudyEntry{}},
		{name: "a release removes the entry",
			steps: []studierStep{{op: "register", w: 0, from: 3}, {op: "register", w: 1, from: 4}, {op: "release", w: 0}},
			want:  map[int]StudyEntry{1: {From: 4}}},
		{name: "the set survives a reopen",
			steps: []studierStep{{op: "register", w: 0, from: 3}, {op: "register", w: 1, from: 4}, {op: "drop", w: 1}, {op: "reopen"}},
			want:  map[int]StudyEntry{0: {From: 3}, 1: {From: 4, Dropped: true}}},
		{name: "a sealed form still keeps its studier set: register, drop and release",
			steps: []studierStep{{op: "register", w: 0, from: 3}, {op: "seal"}, {op: "register", w: 1, from: 4}, {op: "drop", w: 0}, {op: "release", w: 1}, {op: "put", w: 0, entry: StudyEntry{From: 2, Dropped: true}}, {op: "reopen"}},
			want:  map[int]StudyEntry{0: {From: 2, Dropped: true}}},
		{name: "a gone source keeps no set: its file goes, a release passes, a register is refused",
			steps: []studierStep{{op: "register", w: 0, from: 3}, {op: "unlink"}, {op: "release", w: 0}, {op: "register", w: 1, from: 3, want: errNoSuchSource}},
			want:  map[int]StudyEntry{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			be, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { be.Close() })
			src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "studied"}))
			if err != nil {
				t.Fatal(err)
			}
			ws := newWatchers(t, be, 2)
			before, _ := be.FormVersion(src)
			sealed := uint64(0)
			for i, st := range tc.steps {
				var err error
				w := ws[st.w]
				switch st.op {
				case "register":
					_, err = be.retainStudy(src, w, st.from)
				case "drop":
					err = be.dropStudy(src, w)
				case "release":
					err = be.releaseStudy(src, w)
				case "put":
					err = be.putStudyEntry(src, w, st.entry)
				case "seal":
					f, ferr := be.form(src)
					if ferr != nil {
						t.Fatal(ferr)
					}
					_, err = f.Tombstone("deleted")
					sealed = 1
				case "unlink":
					err = be.store.removeLeaf(src, false, nil, nil, be.bury, be.unlinked)
				case "reopen":
					be.Close()
					if be, err = NewXwalBackend(dir, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { be.Close() })
				}
				if st.want == errNoSuchSource && err != nil && strings.Contains(err.Error(), "no such form") {
					err = errNoSuchSource
				}
				if !errors.Is(err, st.want) || (st.want == nil && err != nil) {
					t.Fatalf("step %d (%s): err %v, want %v", i, st.op, err, st.want)
				}
			}
			ix, err := be.StudyIndexOf(src)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]StudyEntry{}
			for i, e := range tc.want {
				want[trimSigil(ws[i])] = e
			}
			if len(ix.Studiers) != len(want) {
				t.Fatalf("set %+v, want %+v", ix.Studiers, want)
			}
			for id, e := range want {
				if got, ok := ix.Studiers[id]; !ok || got != e {
					t.Fatalf("studier %s: %+v (held %v), want %+v", id, got, ok, e)
				}
			}
			if _, live := be.liveSource(trimSigil(src)); live {
				if after, _ := be.FormVersion(src); after != before+sealed {
					t.Fatalf("the source moved from version %d to %d: the studier set must not move it", before, after)
				}
			}
		})
	}
}

func TestTheOpenFoldsPerStudierEntriesIntoTheSourcesFile(t *testing.T) {
	cases := []struct {
		name     string
		dir      map[string]string
		file     map[string]StudyEntry
		want     map[string]StudyEntry
		wantLeft []string
	}{
		{name: "every entry of a source lands in its one file and the directory goes",
			dir:  map[string]string{"aaaa.json": `{"from":3}`, "bbbb.json": `{"from":4,"dropped":true}`},
			want: map[string]StudyEntry{"aaaa": {From: 3}, "bbbb": {From: 4, Dropped: true}}},
		{name: "an unreadable entry folds as dropped from the start, so its pin holds until it settles",
			dir:  map[string]string{"aaaa.json": `{"from": `},
			want: map[string]StudyEntry{"aaaa": {From: 0, Dropped: true}}},
		{name: "a rebase mark stays where its studier reads it",
			dir:      map[string]string{"aaaa.json": `{"from":3}`, "aaaa.rebase": `{}`},
			want:     map[string]StudyEntry{"aaaa": {From: 3}},
			wantLeft: []string{"aaaa.rebase"}},
		{name: "a leftover temporary goes with the entries",
			dir:  map[string]string{"aaaa.json": `{"from":3}`, "bbbb.json.123.tmp": `{"fr`},
			want: map[string]StudyEntry{"aaaa": {From: 3}}},
		{name: "an entry the file already holds keeps the file's value",
			dir:  map[string]string{"aaaa.json": `{"from":3}`, "bbbb.json": `{"from":1}`},
			file: map[string]StudyEntry{"aaaa": {From: 2, Dropped: true}},
			want: map[string]StudyEntry{"aaaa": {From: 2, Dropped: true}, "bbbb": {From: 1}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			be, err := NewXwalBackend(root, 0)
			if err != nil {
				t.Fatal(err)
			}
			src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "studied"}))
			if err != nil {
				t.Fatal(err)
			}
			be.Close()
			bare := trimSigil(src)
			dir := filepath.Join(studyIndexRoot(root), bare)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, body := range tc.dir {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if len(tc.file) > 0 {
				set := map[string]json.RawMessage{}
				for id, e := range tc.file {
					raw, _ := json.Marshal(e)
					set[studierKey(id)] = raw
				}
				pf := &presentFile{path: filepath.Join(studyIndexRoot(root), bare+".json")}
				if err := pf.Stage(form.FromMap(set), 1); err != nil {
					t.Fatal(err)
				}
				if err := pf.Commit(1); err != nil {
					t.Fatal(err)
				}
			}
			fold := &XwalBackend{root: root}
			if err := fold.foldStudierSetsAtOpen(); err != nil {
				t.Fatal(err)
			}
			present, _, err := (&presentFile{path: fold.presentPath(bare)}).Load()
			if err != nil {
				t.Fatal(err)
			}
			ix, err := studierSet(present)
			if err != nil {
				t.Fatal(err)
			}
			if len(ix.Studiers) != len(tc.want) {
				t.Fatalf("folded %+v, want %+v", ix.Studiers, tc.want)
			}
			for id, e := range tc.want {
				if got := ix.Studiers[id]; got != e {
					t.Fatalf("studier %s: %+v, want %+v", id, got, e)
				}
			}
			left, _ := os.ReadDir(dir)
			var names []string
			for _, e := range left {
				names = append(names, e.Name())
			}
			if len(names) != len(tc.wantLeft) || (len(names) > 0 && names[0] != tc.wantLeft[0]) {
				t.Fatalf("left in the old directory: %v, want %v", names, tc.wantLeft)
			}
		})
	}
}
