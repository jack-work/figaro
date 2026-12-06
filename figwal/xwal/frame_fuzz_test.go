package xwal

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// The fast frame decoder is a hand-written grammar beside encoding/json; on any
// frame both accept they must read the same record.
func FuzzFastFrameAgreesWithJSON(f *testing.F) {
	f.Add([]byte(`{"m":3,"p":{"a":1}}`))
	f.Add([]byte(`{"m":3,"p":"x","t":17,"x":{"k":[1,2]}}`))
	f.Add([]byte(`{"m":0,"p64":"YWJj","x":null}`))
	f.Add([]byte(`{"m":1,"p":[1,"]"],"t":2}`))
	f.Fuzz(func(t *testing.T, frame []byte) {
		if !json.Valid(frame) {
			return
		}
		m, p, x, ts, ok := fastDecodeFrame(append([]byte(nil), frame...), false)
		if !ok {
			return
		}
		var o frameObj
		if err := json.Unmarshal(frame, &o); err != nil {
			t.Fatalf("fast path read %q, encoding/json refuses it: %v", frame, err)
		}
		slow, err := o.payload()
		if err != nil {
			t.Fatalf("fast path read %q, slow payload refuses it: %v", frame, err)
		}
		if m != o.M || ts != o.T {
			t.Fatalf("%q: fast m=%d t=%d, slow m=%d t=%d", frame, m, ts, o.M, o.T)
		}
		if !bytes.Equal(p, slow) {
			t.Fatalf("%q: fast payload %q, slow %q", frame, p, slow)
		}
		if !bytes.Equal(x, o.X) {
			t.Fatalf("%q: fast meta %q, slow %q", frame, x, o.X)
		}
	})
}

func FuzzFrameRoundTrip(f *testing.F) {
	f.Add(uint64(7), []byte(`{"a":1}`), []byte(`{"m":2}`), false, int64(5))
	f.Add(uint64(0), []byte("raw\x00bytes"), []byte(nil), true, int64(0))
	f.Fuzz(func(t *testing.T, mainLT uint64, payload, meta []byte, opaque bool, ts int64) {
		if ts < 0 {
			ts = -ts
		}
		if ts < 0 {
			ts = 0
		}
		frame := encodeStampedFrame(mainLT, payload, meta, opaque, nil, ts)
		for _, isMain := range []bool{false, true} {
			r, err := decodeRecordFrom(9, frame, isMain, true)
			if err != nil {
				t.Fatalf("decode %q: %v", frame, err)
			}
			if r.MainLT != mainLT || r.TS != ts || r.ChannelLT != 9 {
				t.Fatalf("%q: got m=%d t=%d", frame, r.MainLT, r.TS)
			}
			if opaque && !bytes.Equal(r.Payload, payload) {
				t.Fatalf("opaque payload %q came back %q", payload, r.Payload)
			}
			if !opaque && len(payload) > 0 && json.Valid(payload) && !jsonEqual(r.Payload, payload) {
				t.Fatalf("json payload %q came back %q", payload, r.Payload)
			}
		}
	})
}

func jsonEqual(a, b []byte) bool {
	var va, vb any
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	if da.Decode(&va) != nil || db.Decode(&vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}
