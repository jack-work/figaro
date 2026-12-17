package form

import (
	"bytes"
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

func ariasShapedKeys(rows int) map[string]json.RawMessage {
	keys := map[string]json.RawMessage{}
	var places []string
	for i := range rows {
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
	return keys
}

func BenchmarkSnapshotDecode(b *testing.B) {
	keys := ariasShapedKeys(1339)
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

func treeFromJSONByInsertions(raw json.RawMessage) (ptree, error) {
	if !json.Valid(raw) {
		var m map[string]json.RawMessage
		return ptree{}, json.Unmarshal(raw, &m)
	}
	p := jsonTree{b: bytes.Clone(raw)}
	p.space()
	switch {
	case p.at('{'):
		return insertionObject(&p)
	case bytes.Equal(p.b[p.i:], []byte("null")):
		return ptree{}, nil
	}
	var m map[string]json.RawMessage
	return ptree{}, json.Unmarshal(raw, &m)
}

func insertionObject(p *jsonTree) (ptree, error) {
	var t ptree
	p.i++
	p.space()
	if p.at('}') {
		p.i++
		return t, nil
	}
	for {
		p.space()
		key, err := p.key()
		if err != nil {
			return ptree{}, err
		}
		p.space()
		p.i++
		p.space()
		if p.at('{') {
			kids, err := insertionObject(p)
			if err != nil {
				return ptree{}, err
			}
			t = ptree{root: setEntry(t.root, &node{key: key, kids: kids, branch: true})}
		} else {
			start := p.i
			p.value()
			t = ptree{root: setEntry(t.root, &node{key: key, value: NewValue(p.b[start:p.i:p.i])})}
		}
		p.space()
		if p.at(',') {
			p.i++
			continue
		}
		p.i++
		return t, nil
	}
}

func sameShape(a, b *node) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.key == b.key && a.branch == b.branch && a.height == b.height && a.size == b.size &&
		bytes.Equal(a.value.Raw(), b.value.Raw()) &&
		sameShape(a.kids.root, b.kids.root) && sameShape(a.left, b.left) && sameShape(a.right, b.right)
}

func balanced(n *node) bool {
	if n == nil {
		return true
	}
	d := nodeHeight(n.left) - nodeHeight(n.right)
	return d >= -1 && d <= 1 && n.height == 1+max(nodeHeight(n.left), nodeHeight(n.right)) &&
		n.size == 1+nodeSize(n.left)+nodeSize(n.right) && balanced(n.left) && balanced(n.right) && balanced(n.kids.root)
}

func TestDecodedObjectsAreTheTreesTheInsertionsMade(t *testing.T) {
	cases := []struct {
		name string
		json string
		flat map[string]string
	}{
		{"empty object", `{}`, map[string]string{}},
		{"null", `null`, map[string]string{}},
		{"sorted keys", `{"a":1,"b":2,"c":3,"d":4,"e":5}`, map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "e": "5"}},
		{"reverse keys", `{"e":5,"d":4,"c":3,"b":2,"a":1}`, map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "e": "5"}},
		{"duplicate key keeps the last", `{"a":1,"b":2,"a":3}`, map[string]string{"a": "3", "b": "2"}},
		{"duplicate nested object keeps the last", `{"a":{"x":1},"a":{"y":2}}`, map[string]string{"a.y": "2"}},
		{"nested", `{"m":{"b":{"c":1},"a":2},"k":"v"}`, map[string]string{"m.b.c": "1", "m.a": "2", "k": `"v"`}},
		{"escaped and unicode keys", `{"w\"eird":1,"é":2,"\u00e9x":3}`, map[string]string{`w"eird`: "1", "é": "2", "éx": "3"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := treeFromJSON(json.RawMessage(c.json))
			if err != nil {
				t.Fatal(err)
			}
			want, _ := treeFromJSONByInsertions(json.RawMessage(c.json))
			if !sameShape(got.root, want.root) {
				t.Fatalf("shape differs from the insertion build for %s", c.json)
			}
			flat := map[string]string{}
			for k, v := range (Snapshot{t: got, raw: &rawBox{}}).All() {
				flat[k] = string(v)
			}
			if !maps.Equal(flat, c.flat) {
				t.Fatalf("reads %v, want %v", flat, c.flat)
			}
		})
	}
}

func TestDecodedTreesMatchTheInsertionBuildOnRandomDocuments(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	keyset := func(n int) []string {
		keys := make([]string, n)
		for i := range keys {
			keys[i] = fmt.Sprintf("k%03d", rng.Intn(n*2))
		}
		return keys
	}
	for i := range 4000 {
		var raw string
		switch i % 4 {
		case 0:
			raw = randomJSON(rng, 6)
		case 1:
			keys := keyset(1 + rng.Intn(60))
			var parts []string
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf(`"%s":%s`, k, randomJSON(rng, 2)))
			}
			raw = "{" + strings.Join(parts, ",") + "}"
		case 2:
			keys := keyset(1 + rng.Intn(60))
			sort.Strings(keys)
			var parts []string
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf(`"%s":%d`, k, rng.Intn(100)))
			}
			raw = "{" + strings.Join(parts, ",") + "}"
		default:
			n := 1 + rng.Intn(200)
			var parts []string
			for j := range n {
				parts = append(parts, fmt.Sprintf(`"a%04d":{"id":"x%d","n":%d}`, j, j, j))
			}
			if rng.Intn(2) == 0 {
				rng.Shuffle(len(parts), func(a, b int) { parts[a], parts[b] = parts[b], parts[a] })
			}
			raw = "{" + strings.Join(parts, ",") + "}"
		}
		got, gotErr := treeFromJSON(json.RawMessage(raw))
		want, wantErr := treeFromJSONByInsertions(json.RawMessage(raw))
		if (gotErr != nil) != (wantErr != nil) {
			t.Fatalf("%s: errors differ: %v vs %v", raw, gotErr, wantErr)
		}
		if gotErr != nil {
			continue
		}
		if !sameShape(got.root, want.root) {
			t.Fatalf("%s: shape differs from the insertion build", raw)
		}
		if !balanced(got.root) {
			t.Fatalf("%s: tree is not a balanced tree with true heights and sizes", raw)
		}
	}
}

func BenchmarkSnapshotOfKeys(b *testing.B) {
	keys := ariasShapedKeys(1339)
	b.Run("build-apply", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = Snapshot{}.Apply(Build(Snapshot{}, keys, nil))
		}
	})
	b.Run("from-map", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = FromMap(keys)
		}
	})
}

func leafOrBranchByCopies(key string, v Value) *node {
	members, isObj := v.members()
	if !isObj {
		return &node{key: key, value: v}
	}
	var kids ptree
	names := make([]string, 0, len(members))
	for k := range members {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		kids = ptree{root: setEntry(kids.root, leafOrBranchByCopies(k, members[k]))}
	}
	return &node{key: key, kids: kids, branch: true}
}

func setPathByCopies(t ptree, segs []string, v Value) ptree {
	head := segs[0]
	if len(segs) == 1 {
		return ptree{root: setEntry(t.root, leafOrBranchByCopies(head, v))}
	}
	var kids ptree
	if cur := lookupExact(t.root, head); cur != nil && cur.branch {
		kids = cur.kids
	}
	kids = setPathByCopies(kids, segs[1:], v)
	return ptree{root: setEntry(t.root, &node{key: head, kids: kids, branch: true})}
}

func fromMapByCopies(m map[string]json.RawMessage) ptree {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var t ptree
	for _, k := range keys {
		t = setPathByCopies(t, strings.Split(k, "."), NewValue(append(json.RawMessage(nil), m[k]...)))
	}
	return t
}

func randomFlatKeys(rng *rand.Rand) map[string]json.RawMessage {
	segs := []string{"a", "b", "c", "arias", "figaro-01", "x y", "é", "", "k0", "k1"}
	m := map[string]json.RawMessage{}
	for range rng.Intn(80) {
		n := 1 + rng.Intn(4)
		parts := make([]string, n)
		for i := range parts {
			parts[i] = segs[rng.Intn(len(segs))]
		}
		m[strings.Join(parts, ".")] = json.RawMessage(randomJSON(rng, 2))
	}
	return m
}

func TestFlatKeysBuildTheTreeTheCopyingBuildMade(t *testing.T) {
	rng := rand.New(rand.NewSource(21))
	for i := range 4000 {
		m := randomFlatKeys(rng)
		if i%5 == 0 {
			m = ariasShapedKeys(1 + rng.Intn(120))
		}
		got := FromMap(m)
		want := fromMapByCopies(m)
		if !sameShape(got.t.root, want.root) {
			t.Fatalf("case %d: FromMap differs node for node from the copying build for %v", i, m)
		}
		if !balanced(got.t.root) {
			t.Fatalf("case %d: tree is not balanced with true heights and sizes", i)
		}
	}
}

func TestFromMapMeansWhatBuildAndApplyMean(t *testing.T) {
	rng := rand.New(rand.NewSource(22))
	for i := range 4000 {
		m := randomFlatKeys(rng)
		if i%5 == 0 {
			m = ariasShapedKeys(1 + rng.Intn(120))
		}
		want := Snapshot{}.Apply(Build(Snapshot{}, m, nil))
		got := FromMap(m)
		wb, _ := encodeTree(want.t)
		gb, _ := encodeTree(got.t)
		if string(wb) != string(gb) {
			t.Fatalf("case %d: FromMap encodes as\n%s\nbut Build and Apply as\n%s\nfor %v", i, gb, wb, m)
		}
	}
}
