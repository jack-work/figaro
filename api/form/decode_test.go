package form

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"sort"
	"strings"
	"testing"
)

// treeFromJSONByMaps is the decoder as it was first written: one map decode
// per level, so every byte was scanned once per level of nesting.
func treeFromJSONByMaps(raw json.RawMessage) (ptree, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return ptree{}, err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var t ptree
	for _, k := range keys {
		v := m[k]
		if sub, ok := asNestedObject(v); ok {
			kids, err := treeFromJSONByMaps(sub)
			if err != nil {
				return ptree{}, err
			}
			t = ptree{root: setEntry(t.root, &node{key: k, kids: kids, branch: true})}
			continue
		}
		t = ptree{root: setEntry(t.root, &node{key: k, value: NewValue(v)})}
	}
	return t, nil
}

func randomJSON(rng *rand.Rand, depth int) string {
	switch n := rng.Intn(10); {
	case depth > 0 && n < 4:
		var parts []string
		for i := range rng.Intn(5) {
			key := fmt.Sprintf("k%d", rng.Intn(6))
			switch rng.Intn(6) {
			case 0:
				key = `w\"eird` + key
			case 1:
				key = "é" + key
			case 2:
				key = `\u00e9` + key
			case 3:
				key = "bad\xff\xfe" + key
			}
			sep := []string{":", " : ", ":\n\t"}[rng.Intn(3)]
			parts = append(parts, fmt.Sprintf(`"%s"%s%s`, key, sep, randomJSON(rng, depth-1)))
			_ = i
		}
		return "{" + strings.Join(parts, []string{",", " , ", ",\n"}[rng.Intn(3)]) + "}"
	case depth > 0 && n < 5:
		var parts []string
		for range rng.Intn(4) {
			parts = append(parts, randomJSON(rng, depth-1))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case n < 7:
		return []string{`"plain"`, `"with \"quotes\" and \\ slashes"`, `"brace } and ] and , inside"`, `"\u2603 snow"`, `""`}[rng.Intn(5)]
	case n < 9:
		return []string{"0", "-1", "1796000000000", "3.25e-7", "12345678901234567890"}[rng.Intn(5)]
	}
	return []string{"true", "false", "null"}[rng.Intn(3)]
}

func TestTheOnePassDecoderBuildsTheTreeTheMapDecoderDid(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for i := range 3000 {
		raw := "{" + fmt.Sprintf(`"top%d": %s, "a": %s`, i%3, randomJSON(rng, 5), randomJSON(rng, 4)) + "}"
		if rng.Intn(4) == 0 {
			raw = randomJSON(rng, 6)
		}
		want, wantErr := treeFromJSONByMaps(json.RawMessage(raw))
		got, gotErr := treeFromJSON(json.RawMessage(raw))
		if (wantErr != nil) != (gotErr != nil) {
			t.Fatalf("%s: the map decoder said %v, the one-pass decoder %v", raw, wantErr, gotErr)
		}
		if wantErr != nil {
			continue
		}
		w := maps.Collect(Snapshot{t: want, raw: &rawBox{}}.All())
		g := maps.Collect(Snapshot{t: got, raw: &rawBox{}}.All())
		if !maps.EqualFunc(g, w, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
			t.Fatalf("%s:\none pass %v\nmaps     %v", raw, g, w)
		}
		wb, _ := encodeTree(want)
		gb, _ := encodeTree(got)
		if string(wb) != string(gb) {
			t.Fatalf("%s: encodes as\n%s\nnot\n%s", raw, gb, wb)
		}
	}
}

func TestTheOnePassDecoderDoesNotHoldTheCallersBuffer(t *testing.T) {
	raw := []byte(`{"a":{"b":"kept"}}`)
	var s Snapshot
	if err := s.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	copy(raw, []byte(`{"a":{"b":"XXXX"}}`))
	if v, _ := s.Get("a.b"); string(v) != `"kept"` {
		t.Fatalf("a.b reads %s after the caller reused its buffer", v)
	}
}

func BenchmarkSnapshotDecode(b *testing.B) {
	keys := map[string]json.RawMessage{}
	var places []string
	for i := range 1339 {
		at := fmt.Sprintf("arias.figaro-%04d", i)
		if i >= 400 {
			at = places[(i*7)%len(places)] + fmt.Sprintf(".forks.figaro-%04d", i)
		}
		places = append(places, at)
		for _, k := range []string{"id", "state", "mantra", "cwd"} {
			keys[at+"."+k] = json.RawMessage(fmt.Sprintf("%q", fmt.Sprintf("%s value of row %d", k, i)))
		}
		for _, k := range []string{"ctx", "ctx_limit", "active_at", "recency", "reaps_at"} {
			keys[at+"."+k] = json.RawMessage(fmt.Sprint(1796000000000 + i))
		}
	}
	raw, _ := json.Marshal(FromMap(keys))
	b.SetBytes(int64(len(raw)))
	b.Run("one-pass", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var s Snapshot
			if err := s.UnmarshalJSON(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("map-per-level", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := treeFromJSONByMaps(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
}
