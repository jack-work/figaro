package store

import (
	"bytes"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/xwal"
)

func compactJSON(t *testing.T, b []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		t.Fatalf("compact %q: %v", b, err)
	}
	return out.String()
}

// The row splitter stands in for encoding/json on the wire path: on any JSON a
// store payload can hold, it answers with encoding/json's rows or not at all.
func FuzzSplitJSONArrayAgreesWithEncodingJSON(f *testing.F) {
	for _, s := range []string{`[]`, ` [ ] `, `[1]`, `[1,2]`, `["a,]",{"b":[1,{}]}]`, `[1 ]`, `[[],[[]]]`, `["\"]"]`, `[1,]`, `{}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if !json.Valid(b) {
			return
		}
		rows, ok := splitJSONArray(b)
		var want []json.RawMessage
		err := json.Unmarshal(b, &want)
		if !ok {
			if err == nil && len(want) > 0 && bytes.HasPrefix(bytes.TrimSpace(b), []byte("[")) {
				t.Fatalf("splitter refused the array %q", b)
			}
			return
		}
		if err != nil {
			t.Fatalf("splitter accepted %q, encoding/json refuses it: %v", b, err)
		}
		if len(rows) != len(want) {
			t.Fatalf("%q: %d rows, encoding/json sees %d", b, len(rows), len(want))
		}
		for i := range rows {
			if !bytes.Equal(rows[i], want[i]) {
				t.Fatalf("%q row %d: %q, encoding/json gives %q", b, i, rows[i], want[i])
			}
		}
	})
}

func FuzzEntryMetaRoundTrip(f *testing.F) {
	f.Add("", "")
	f.Add("abc", "")
	f.Add("", "def")
	f.Add("a\"b", "\\")
	f.Fuzz(func(t *testing.T, fp, rec string) {
		if !utf8.ValidString(fp) || !utf8.ValidString(rec) {
			return
		}
		gotFP, gotRec := decodeMeta(encodeMeta(fp, rec))
		if gotFP != fp || gotRec != rec {
			t.Fatalf("meta (%q,%q) came back (%q,%q)", fp, rec, gotFP, gotRec)
		}
	})
}

func FuzzDecodeMetaNeverPanics(f *testing.F) {
	f.Add([]byte(`"legacy"`))
	f.Add([]byte(`{"fp":"a","rec":"b"}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, b []byte) {
		decodeMeta(b)
	})
}

// A stored record decodes the same with and without aliasing the rows.
func FuzzDecodeRecordAliasedAgrees(f *testing.F) {
	f.Add([]byte(`[{"a":1},2,"x"]`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`null`))
	f.Add([]byte(`[1 ]`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		if !json.Valid(payload) {
			return
		}
		r := xwal.Record{ChannelLT: 3, MainLT: 7, Payload: payload}
		owned, okOwned := decodeRecord[[]json.RawMessage](r)
		aliased, okAliased := decodeRecordAliased[[]json.RawMessage](r)
		if okOwned != okAliased {
			t.Fatalf("%q: owned ok=%v, aliased ok=%v", payload, okOwned, okAliased)
		}
		if !okOwned {
			return
		}
		if len(owned.Payload) != len(aliased.Payload) {
			t.Fatalf("%q: owned %d rows, aliased %d", payload, len(owned.Payload), len(aliased.Payload))
		}
		for i := range owned.Payload {
			if !bytes.Equal(owned.Payload[i], aliased.Payload[i]) {
				t.Fatalf("%q row %d: owned %q, aliased %q", payload, i, owned.Payload[i], aliased.Payload[i])
			}
		}
	})
}

var fuzzFormKeys = []string{"a", "b", "a.x", "a.y.z", "system", "system.k", "system.seqs_x", "n", "q.r"}
var fuzzFormValues = []string{`"s"`, `1`, `{}`, `{"m":1}`, `[1,2]`, `true`, `""`, `{"x":{"y":2}}`}

type byteStream struct {
	b []byte
	i int
}

func (s *byteStream) next() (byte, bool) {
	if s.i >= len(s.b) {
		return 0, false
	}
	c := s.b[s.i]
	s.i++
	return c, true
}

func (s *byteStream) pick(n int) int {
	c, _ := s.next()
	return int(c) % n
}

func fuzzPatch(s *byteStream) form.Patch {
	set := map[string]json.RawMessage{}
	var remove []string
	n := 1 + s.pick(3)
	for i := 0; i < n; i++ {
		k := fuzzFormKeys[s.pick(len(fuzzFormKeys))]
		if s.pick(5) == 0 {
			remove = append(remove, k)
			continue
		}
		v := fuzzFormValues[s.pick(len(fuzzFormValues))]
		set[k] = json.RawMessage(v)
	}
	return form.Build(form.Snapshot{}, set, remove)
}

func fuzzRecords(t *testing.T, s *byteStream) [][]byte {
	var out [][]byte
	for {
		if _, ok := s.next(); !ok {
			return out
		}
		rec := formRecord{Patch: fuzzPatch(s)}
		if s.pick(2) == 0 {
			rec.Principal = []string{"", "p", "q"}[s.pick(3)]
			rec.Client = []string{"c", "d"}[s.pick(2)]
			rec.Seq = uint64(s.pick(6))
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, raw)
	}
}

func snapshotJSON(t *testing.T, s form.Snapshot) any {
	t.Helper()
	raw, err := s.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return v
}

// Folding is cut at every watermark, so folding A then B from the watermark
// A left must equal folding A and B in one pass: the snapshot and the seqs.
func FuzzFormFoldSplitsAtAnyWatermark(f *testing.F) {
	f.Add([]byte{1, 0, 4, 1, 1, 1, 1, 2, 3, 1, 4, 1, 1, 1, 1, 3}, uint8(1))
	f.Add([]byte{1, 0, 0, 0, 1, 1, 0, 1, 0, 0, 2}, uint8(1))
	f.Fuzz(func(t *testing.T, script []byte, cut uint8) {
		recs := fuzzRecords(t, &byteStream{b: script})
		if len(recs) == 0 {
			return
		}
		k := int(cut) % (len(recs) + 1)
		whole, err := formFold(nil, recs)
		if err != nil {
			return
		}
		mid, err := formFold(nil, recs[:k])
		if err != nil {
			t.Fatalf("prefix fold failed where the whole fold did not: %v", err)
		}
		split, err := formFold(mid, recs[k:])
		if err != nil {
			t.Fatalf("fold from the watermark: %v", err)
		}
		ws, wseq, err := decodeFormWatermark(whole)
		if err != nil {
			t.Fatal(err)
		}
		ss, sseq, err := decodeFormWatermark(split)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(snapshotJSON(t, ws), snapshotJSON(t, ss)) {
			t.Fatalf("cut at %d of %d:\nwhole %s\nsplit %s", k, len(recs), whole, split)
		}
		if len(wseq) == 0 && len(sseq) == 0 {
			return
		}
		if !reflect.DeepEqual(wseq, sseq) {
			t.Fatalf("cut at %d of %d: seqs whole %v, split %v\nwhole %s\nsplit %s", k, len(recs), wseq, sseq, whole, split)
		}
	})
}

func FuzzFormWatermarkDecodeNeverPanics(f *testing.F) {
	f.Add([]byte(`{"system":{"seqs":[["1:pc",3]]}}`))
	f.Add([]byte(`{"system":{"seqs_empty":[["1:pc",3]]}}`))
	f.Add([]byte(`{"system":{"seqs":[[1,2]]}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		snap, seqs, err := decodeFormWatermark(raw)
		if err != nil {
			return
		}
		if _, err := encodeFormWatermark(snap, seqs); err != nil {
			t.Fatalf("decoded %q but cannot encode it back: %v", raw, err)
		}
	})
}

func FuzzReadFlatPatchNeverPanics(f *testing.F) {
	f.Add([]byte(`{"set":{"a":1},"remove":["b"]}`))
	f.Add([]byte(`{"m":1,"p":{"set":{}}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if frame, p, ok := framePayload(raw); ok {
			if frame == nil || len(p) == 0 {
				t.Fatalf("framePayload ok with nothing in hand for %q", raw)
			}
			readFlatPatch(p)
		}
		readFlatPatch(raw)
	})
}

func FuzzCheckpointFileRoundTrip(f *testing.F) {
	f.Add(uint64(7), uint32(99), []byte(`{"a":1}`))
	f.Add(uint64(0), uint32(0), []byte{})
	f.Add(uint64(1), uint32(1), []byte("two\nlines"))
	f.Fuzz(func(t *testing.T, v uint64, recordCRC uint32, body []byte) {
		dir := t.TempDir()
		if err := writeCheckpointFile(dir, v, recordCRC, body); err != nil {
			t.Fatal(err)
		}
		c, err := readCheckpointFile(filepath.Join(dir, checkpointName(v)))
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if c.Version != v || c.RecordCRC != recordCRC || !bytes.Equal(c.body, body) {
			t.Fatalf("wrote (%d,%d,%q), read (%d,%d,%q)", v, recordCRC, body, c.Version, c.RecordCRC, c.body)
		}
		if got := checkpointVersions(dir); len(got) != 1 || got[0] != v {
			t.Fatalf("versions %v, want [%d]", got, v)
		}
	})
}

// A damaged checkpoint is refused, never half-read: whatever is accepted
// carries a body whose length and CRC match its header.
func FuzzReadCheckpointFileRefusesDamage(f *testing.F) {
	f.Add([]byte(checkpointMagic + `{"version":1,"record_crc":2,"body_crc":0,"body_len":0}` + "\n"))
	f.Add([]byte(checkpointMagic + `{"version":1}`))
	f.Add([]byte("FIGCKPT1"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		path := filepath.Join(t.TempDir(), "x.ckpt")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := readCheckpointFile(path)
		if err != nil {
			return
		}
		if len(c.body) != c.BodyLen || crc32.ChecksumIEEE(c.body) != c.BodyCRC {
			t.Fatalf("accepted a checkpoint whose body does not match its header: %+v", c)
		}
	})
}
