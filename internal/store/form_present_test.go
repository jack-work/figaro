package store

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/formguard"
)

type presentWriteRow struct {
	set    map[string]string
	remove []string
	patch  map[string]string
	guards []formguard.Guard
	want   error
}

func presentPatch(kv map[string]string) form.Patch {
	p := form.Patch{}
	for k, v := range kv {
		p = p.With(k, json.RawMessage(v))
	}
	return p
}

func TestPresentStateWritesAsOneBatch(t *testing.T) {
	cases := []struct {
		name         string
		presentOnly  bool
		seed         map[string]string
		batch        []presentWriteRow
		wantPresent  map[string]string
		wantAbsent   []string
		wantPVersion uint64
	}{
		{name: "an unguarded present write lands and bumps the present version once",
			presentOnly: true, seed: map[string]string{"generation": "1"},
			batch:       []presentWriteRow{{set: map[string]string{"generation": "2"}}},
			wantPresent: map[string]string{"generation": "2"}, wantPVersion: 2},
		{name: "an equal guard that holds lets the write land",
			presentOnly: true, seed: map[string]string{"generation": "1"},
			batch:       []presentWriteRow{{set: map[string]string{"listing_ref": "7"}, guards: []formguard.Guard{{Key: "generation", Present: true, Equal: json.RawMessage("1")}}}},
			wantPresent: map[string]string{"listing_ref": "7"}, wantPVersion: 2},
		{name: "an equal guard that fails refuses the write and moves nothing",
			presentOnly: true, seed: map[string]string{"generation": "2"},
			batch:      []presentWriteRow{{set: map[string]string{"listing_ref": "7"}, guards: []formguard.Guard{{Key: "generation", Present: true, Equal: json.RawMessage("1")}}, want: formguard.ErrGuard}},
			wantAbsent: []string{"listing_ref"}, wantPVersion: 1},
		{name: "an equal guard on an absent key refuses",
			presentOnly: true,
			batch:       []presentWriteRow{{set: map[string]string{"listing_ref": "7"}, guards: []formguard.Guard{{Key: "generation", Present: true, Equal: json.RawMessage("1")}}, want: formguard.ErrGuard}},
			wantAbsent:  []string{"listing_ref"}, wantPVersion: 0},
		{name: "equal compares JSON values, not spellings",
			presentOnly: true, seed: map[string]string{"owner": `{"generation":1,"valid":true}`},
			batch:       []presentWriteRow{{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "owner", Present: true, Equal: json.RawMessage(`{"valid": true, "generation": 1}`)}}}},
			wantPresent: map[string]string{"x": "1"}, wantPVersion: 2},
		{name: "below holds for a smaller count",
			presentOnly: true, seed: map[string]string{"completed": "4"},
			batch:       []presentWriteRow{{set: map[string]string{"completed": "5"}, guards: []formguard.Guard{{Key: "completed", Present: true, Below: 6}}}},
			wantPresent: map[string]string{"completed": "5"}, wantPVersion: 2},
		{name: "below refuses an equal count",
			presentOnly: true, seed: map[string]string{"completed": "6"},
			batch:       []presentWriteRow{{set: map[string]string{"completed": "5"}, guards: []formguard.Guard{{Key: "completed", Present: true, Below: 6}}, want: formguard.ErrGuard}},
			wantPresent: map[string]string{"completed": "6"}, wantPVersion: 1},
		{name: "below counts an absent key as zero",
			presentOnly: true,
			batch:       []presentWriteRow{{set: map[string]string{"completed": "1"}, guards: []formguard.Guard{{Key: "completed", Present: true, Below: 1}}}},
			wantPresent: map[string]string{"completed": "1"}, wantPVersion: 1},
		{name: "below refuses a value that is not a count",
			presentOnly: true, seed: map[string]string{"completed": `"x"`},
			batch:        []presentWriteRow{{set: map[string]string{"completed": "1"}, guards: []formguard.Guard{{Key: "completed", Present: true, Below: 9}}, want: formguard.ErrGuard}},
			wantPVersion: 1},
		{name: "absent holds for a missing key and refuses a held one",
			presentOnly: true, seed: map[string]string{"remembered.a": "1"},
			batch: []presentWriteRow{
				{set: map[string]string{"remembered.b": "2"}, guards: []formguard.Guard{{Key: "remembered.b", Present: true, Absent: true}}},
				{set: map[string]string{"remembered.a": "3"}, guards: []formguard.Guard{{Key: "remembered.a", Present: true, Absent: true}}, want: formguard.ErrGuard},
			},
			wantPresent: map[string]string{"remembered.a": "1", "remembered.b": "2"}, wantPVersion: 2},
		{name: "every guard on a write must hold",
			presentOnly: true, seed: map[string]string{"generation": "1", "completed": "9"},
			batch:       []presentWriteRow{{set: map[string]string{"completed": "5"}, guards: []formguard.Guard{{Key: "generation", Present: true, Equal: json.RawMessage("1")}, {Key: "completed", Present: true, Below: 6}}, want: formguard.ErrGuard}},
			wantPresent: map[string]string{"completed": "9"}, wantPVersion: 1},
		{name: "a refused write spares the rest of its batch, and the batch folds to one present version",
			presentOnly: true, seed: map[string]string{"generation": "1"},
			batch: []presentWriteRow{
				{set: map[string]string{"generation": "2"}, guards: []formguard.Guard{{Key: "generation", Present: true, Equal: json.RawMessage("1")}}},
				{set: map[string]string{"listing_ref": "3"}, guards: []formguard.Guard{{Key: "generation", Present: true, Equal: json.RawMessage("1")}}, want: formguard.ErrGuard},
				{set: map[string]string{"listing_ref": "4"}, guards: []formguard.Guard{{Key: "generation", Present: true, Equal: json.RawMessage("2")}}},
			},
			wantPresent: map[string]string{"generation": "2", "listing_ref": "4"}, wantPVersion: 2},
		{name: "a write that changes nothing does not move the present version",
			presentOnly: true, seed: map[string]string{"generation": "1"},
			batch:       []presentWriteRow{{set: map[string]string{"generation": "1"}}},
			wantPresent: map[string]string{"generation": "1"}, wantPVersion: 1},
		{name: "a prefix guard with absent holds while no key sits under the prefix",
			presentOnly: true, seed: map[string]string{"studied": "1", "studierx": "1"},
			batch:       []presentWriteRow{{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Absent: true}}}},
			wantPresent: map[string]string{"x": "1"}, wantPVersion: 2},
		{name: "a prefix guard with absent refuses a key under the prefix, nested or flat",
			presentOnly: true, seed: map[string]string{"studier.a": `{"from":3,"dropped":true}`},
			batch:      []presentWriteRow{{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Absent: true}}, want: formguard.ErrGuard}},
			wantAbsent: []string{"x"}, wantPVersion: 1},
		{name: "a prefix guard alone refuses while no key sits under the prefix",
			presentOnly: true, seed: map[string]string{"studied": "1"},
			batch:      []presentWriteRow{{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true}}, want: formguard.ErrGuard}},
			wantAbsent: []string{"x"}, wantPVersion: 1},
		{name: "a prefix guard alone holds for one key under the prefix",
			presentOnly: true, seed: map[string]string{"studier.a": `{"from":3}`},
			batch:       []presentWriteRow{{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true}}}},
			wantPresent: map[string]string{"x": "1"}, wantPVersion: 2},
		{name: "a prefix guard sees a key removed earlier in the batch as gone",
			presentOnly: true, seed: map[string]string{"studier.a": `{"from":3}`},
			batch: []presentWriteRow{
				{remove: []string{"studier.a"}},
				{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Absent: true}}},
			},
			wantPresent: map[string]string{"x": "1"}, wantAbsent: []string{"studier.a"}, wantPVersion: 2},
		{name: "a prefix guard sees a key added earlier in the batch",
			presentOnly: true,
			batch: []presentWriteRow{
				{set: map[string]string{"studier.a": `{"from":1}`}},
				{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Absent: true}}, want: formguard.ErrGuard},
			},
			wantPresent: map[string]string{"studier.a": `{"from":1}`}, wantAbsent: []string{"x"}, wantPVersion: 1},
		{name: "a prefix guard takes only absent: equal or below beside it refuses",
			presentOnly: true, seed: map[string]string{"studier.a": "1"},
			batch: []presentWriteRow{
				{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Equal: json.RawMessage("1")}}, want: formguard.ErrGuard},
				{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Present: true, Below: 9}}, want: formguard.ErrGuard},
			},
			wantAbsent: []string{"x"}, wantPVersion: 1},
		{name: "a prefix guard on patched state reads patched keys, not present ones",
			seed: map[string]string{"studier.a": `{"from":3}`},
			batch: []presentWriteRow{
				{set: map[string]string{"x": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Absent: true}}},
				{patch: map[string]string{"studier.b": "1"}},
				{set: map[string]string{"y": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true, Absent: true}}, want: formguard.ErrGuard},
				{set: map[string]string{"z": "1"}, guards: []formguard.Guard{{Key: "studier.", Prefix: true}}},
			},
			wantPresent: map[string]string{"x": "1", "z": "1"}, wantAbsent: []string{"y"}, wantPVersion: 2},
		{name: "a present-only form refuses a patched write",
			presentOnly:  true,
			batch:        []presentWriteRow{{patch: map[string]string{"name": `"x"`}, want: ErrPresentOnly}},
			wantPVersion: 0},
		{name: "a logged form takes present beside patched in one write",
			seed:        map[string]string{"generation": "1"},
			batch:       []presentWriteRow{{patch: map[string]string{"name": `"x"`}, set: map[string]string{"generation": "2"}}},
			wantPresent: map[string]string{"generation": "2"}, wantPVersion: 2},
		{name: "a guard on patched state reads patched state, not present",
			seed:        map[string]string{"generation": "1"},
			batch:       []presentWriteRow{{set: map[string]string{"generation": "2"}, guards: []formguard.Guard{{Key: "generation", Equal: json.RawMessage("1")}}, want: formguard.ErrGuard}},
			wantPresent: map[string]string{"generation": "1"}, wantPVersion: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := NewMemForm()
			if tc.presentOnly {
				f = NewPresentForm()
			}
			defer f.Close()
			if len(tc.seed) > 0 {
				if _, err := f.ApplyWrite(FormWrite{Present: presentPatch(tc.seed)}); err != nil {
					t.Fatal(err)
				}
			}
			versionBefore := f.Read().Version
			start, _ := f.Present()
			writes := make([]*formWrite, len(tc.batch))
			for i, row := range tc.batch {
				present := form.Merge(presentPatch(row.set), form.Build(start, nil, row.remove))
				writes[i] = &formWrite{patch: presentPatch(row.patch), present: present, guards: row.guards}
			}
			f.runBatch(writes)
			for i, row := range tc.batch {
				if got := writes[i].result.err; !errors.Is(got, row.want) || (row.want == nil && got != nil) {
					t.Fatalf("write %d: err %v, want %v", i, got, row.want)
				}
			}
			present, pversion := f.Present()
			for k, v := range tc.wantPresent {
				raw, ok := present.Get(k)
				if !ok || !formguard.SameJSON(raw, json.RawMessage(v)) {
					t.Fatalf("present %s = %s (held %v), want %s", k, raw, ok, v)
				}
			}
			for _, k := range tc.wantAbsent {
				if _, ok := present.Get(k); ok {
					t.Fatalf("present %s is held, want absent", k)
				}
			}
			if pversion != tc.wantPVersion {
				t.Fatalf("present version %d, want %d", pversion, tc.wantPVersion)
			}
			patchedWrites := 0
			for i, row := range tc.batch {
				if len(row.patch) > 0 && writes[i].result.err == nil {
					patchedWrites++
				}
			}
			if got := f.Read().Version - versionBefore; got != uint64(patchedWrites) {
				t.Fatalf("patched version moved %d, want %d: present writes must not move it", got, patchedWrites)
			}
		})
	}
}

var errDecidedNo = errors.New("decided no")

var decisions = map[string]Decision{
	"count up": func(_, present form.Snapshot) (form.Patch, form.Patch, error) {
		n := 0
		if raw, ok := present.Get("n"); ok {
			_ = json.Unmarshal(raw, &n)
		}
		return form.Patch{}, form.Build(present, map[string]json.RawMessage{"n": json.RawMessage(strconv.Itoa(n + 1))}, nil), nil
	},
	"name the count": func(_, present form.Snapshot) (form.Patch, form.Patch, error) {
		raw, ok := present.Get("n")
		if !ok {
			raw = json.RawMessage("0")
		}
		return form.Patch{}.With("name", json.RawMessage(`"n`+string(raw)+`"`)), form.Patch{}, nil
	},
	"refuse": func(_, _ form.Snapshot) (form.Patch, form.Patch, error) {
		return form.Patch{}, form.Patch{}, errDecidedNo
	},
	"refuse once named": func(patched, _ form.Snapshot) (form.Patch, form.Patch, error) {
		if patched.Has("name") {
			return form.Patch{}, form.Patch{}, errDecidedNo
		}
		return form.Patch{}, form.Patch{}, nil
	},
	"nothing": func(_, _ form.Snapshot) (form.Patch, form.Patch, error) {
		return form.Patch{}, form.Patch{}, nil
	},
}

func TestADecisionIsJudgedOnTheStateFoldedBeforeIt(t *testing.T) {
	type decideRow struct {
		decide string
		set    map[string]string
		guards []formguard.Guard
		want   error
	}
	cases := []struct {
		name         string
		seed         map[string]string
		batch        []decideRow
		wantPresent  map[string]string
		wantName     string
		wantRecords  uint64
		wantPVersion uint64
	}{
		{name: "each decision reads the present state the writes before it folded",
			seed:        map[string]string{"n": "1"},
			batch:       []decideRow{{decide: "count up"}, {decide: "count up"}, {set: map[string]string{"x": "1"}}, {decide: "count up"}},
			wantPresent: map[string]string{"n": "4", "x": "1"}, wantPVersion: 2},
		{name: "a decided patched write is recorded once and reads the present state folded before it",
			batch:       []decideRow{{decide: "count up"}, {decide: "name the count"}, {decide: "count up"}},
			wantPresent: map[string]string{"n": "2"}, wantName: `"n1"`, wantRecords: 1, wantPVersion: 1},
		{name: "a decision reads the patched state a write before it recorded",
			batch:    []decideRow{{decide: "refuse once named"}, {decide: "name the count"}, {decide: "refuse once named", want: errDecidedNo}},
			wantName: `"n0"`, wantRecords: 1},
		{name: "a refusing decision answers its write and spares the rest of the batch",
			seed:        map[string]string{"n": "1"},
			batch:       []decideRow{{decide: "count up"}, {decide: "refuse", set: map[string]string{"x": "1"}, want: errDecidedNo}, {decide: "count up"}},
			wantPresent: map[string]string{"n": "3"}, wantPVersion: 2},
		{name: "a guard that refuses comes before the decision, which is never asked",
			seed:        map[string]string{"n": "1"},
			batch:       []decideRow{{decide: "refuse", guards: []formguard.Guard{{Key: "n", Present: true, Equal: json.RawMessage("2")}}, want: formguard.ErrGuard}, {decide: "count up", guards: []formguard.Guard{{Key: "n", Present: true, Equal: json.RawMessage("1")}}}},
			wantPresent: map[string]string{"n": "2"}, wantPVersion: 2},
		{name: "a decision of nothing moves neither version",
			seed:        map[string]string{"n": "1"},
			batch:       []decideRow{{decide: "nothing"}},
			wantPresent: map[string]string{"n": "1"}, wantPVersion: 1},
		{name: "a decision adds to the present patch its write carries",
			batch:       []decideRow{{decide: "count up", set: map[string]string{"x": "1"}}},
			wantPresent: map[string]string{"n": "1", "x": "1"}, wantPVersion: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := NewMemForm()
			defer f.Close()
			if len(tc.seed) > 0 {
				if _, err := f.ApplyWrite(FormWrite{Present: presentPatch(tc.seed)}); err != nil {
					t.Fatal(err)
				}
			}
			writes := make([]*formWrite, len(tc.batch))
			for i, row := range tc.batch {
				writes[i] = &formWrite{present: presentPatch(row.set), guards: row.guards, decide: decisions[row.decide]}
			}
			f.runBatch(writes)
			for i, row := range tc.batch {
				if got := writes[i].result.err; !errors.Is(got, row.want) || (row.want == nil && got != nil) {
					t.Fatalf("write %d: err %v, want %v", i, got, row.want)
				}
			}
			present, pversion := f.Present()
			for k, v := range tc.wantPresent {
				raw, ok := present.Get(k)
				if !ok || !formguard.SameJSON(raw, json.RawMessage(v)) {
					t.Fatalf("present %s = %s (held %v), want %s", k, raw, ok, v)
				}
			}
			if pversion != tc.wantPVersion {
				t.Fatalf("present version %d, want %d", pversion, tc.wantPVersion)
			}
			at := f.Read()
			if at.Version != tc.wantRecords {
				t.Fatalf("patched version %d, want %d", at.Version, tc.wantRecords)
			}
			if name, _ := at.Snapshot.Get("name"); tc.wantName != "" && string(name) != tc.wantName {
				t.Fatalf("name %s, want %s", name, tc.wantName)
			}
		})
	}
}
