package xwal

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// Every frame shape, written or not, decodes as encoding/json decodes it:
// both read the same record, or both refuse.
var frameShapes = []string{
	`{"c":{"form":2,"study:a":7},"m":312,"p":{"content":[],"role":"user"},"t":5,"x":"meta"}`,
	`{"m":312,"p":{"a":1},"t":5,"x":"meta","c":{"form":2}}`,
	`{"x":"meta","t":5,"p":{"a":1},"m":312,"c":{"form":2}}`,
	`{"p64":"YWJj","c":{"a":1},"m":1}`,
	`{"m":1,"p":{"s":"a\"b\\c\u0041,}]"},"c":{"q\"r":3}}`,
	`{"m":1,"p":"\u007b","x":"\"}"}`,
	`{"m":18446744073709551615,"p":1}`,
	`{"m":18446744073709551616,"p":1}`,
	`{"m":1,"p":1,"t":9223372036854775807}`,
	`{"m":1,"p":1,"t":9223372036854775808}`,
	`{"m":1,"p":1,"t":-1}`,
	`{"m":1.0,"p":1}`,
	`{"m":1e2,"p":1}`,
	`{"m":01,"p":1}`,
	`{"m":1,"p":1,"c":{"a":18446744073709551615}}`,
	`{"m":1,"p":1,"c":{"a":-1}}`,
	`{"m":1,"p":1,"c":{"a":1,"a":2}}`,
	`{"m":1,"p":1,"c":null}`,
	`{"m":1,"p":1,"c":{}}`,
	`{"m":1,"p":1,"zz":2}`,
	`{"M":5,"p":1}`,
	`{"m":1,"P":2}`,
	`{"m":1,"p":1,"M":2}`,
	`{"m":1,"p":1,"m":2}`,
	`{"\u006d":4,"p":1}`,
	`{"m":1,"p":1,"p64":"YWJj"}`,
	`{"m":1,"p64":null}`,
	`{"m":1,"p64":"YW\nJj"}`,
	`{"m":1,"p64":"!!"}`,
	`{"m":1}`,
	`{}`,
	`{"m":1,"p":{"a":1}`,
	`{"m":1,"p":{"a":1}}}`,
	`{"m":1,"p":{"a":1},}`,
	`{"m":1,"p":tru}`,
	`{"m":1,"p":"abc}`,
	`{"c":{"a":1},"m":1,"p":`,
	`{"c":{"a":1}`,
	`{"m":1,"p":1}garbage`,
	`[{"m":1,"p":1}]`,
	`{"m":1,"p":2 }`,
	`{"m":1,"p": 2}`,
	`{"m":1,"p":true ,"x":3}`,
	`{"m":1,"p":{},"x": null}`,
	`{"c":{"a":1},"m":1,"p":null }`,
	"{\"m\":1,\"p\":\"s\"\n}",
}

func slowRecord(f []byte) (Record, error) {
	var o frameObj
	if err := json.Unmarshal(f, &o); err != nil {
		return Record{}, err
	}
	p, err := o.payload()
	if err != nil {
		return Record{}, err
	}
	return Record{MainLT: o.M, Payload: p, Meta: o.X, TS: o.T, Cursors: o.C}, nil
}

func sameRecord(a, b Record) bool {
	return a.MainLT == b.MainLT && a.TS == b.TS && bytes.Equal(a.Payload, b.Payload) &&
		bytes.Equal(a.Meta, b.Meta) && reflect.DeepEqual(a.Cursors, b.Cursors)
}

func TestEveryFrameShapeDecodesAsEncodingJSONDoes(t *testing.T) {
	for _, shape := range frameShapes {
		f := []byte(shape)
		got, gerr := decodeRecordFrom(0, append([]byte(nil), f...), false)
		want, werr := slowRecord(f)
		switch {
		case (gerr == nil) != (werr == nil):
			t.Errorf("%s: decode err %v, encoding/json err %v", shape, gerr, werr)
		case gerr == nil && !sameRecord(got, want):
			t.Errorf("%s: decode %+v, encoding/json %+v", shape, got, want)
		}
	}
}

func FuzzEveryFrameDecodesAsEncodingJSONDoes(f *testing.F) {
	for _, shape := range frameShapes {
		f.Add([]byte(shape))
	}
	f.Fuzz(func(t *testing.T, frame []byte) {
		got, gerr := decodeRecordFrom(0, append([]byte(nil), frame...), false)
		want, werr := slowRecord(frame)
		if (gerr == nil) != (werr == nil) || gerr == nil && !sameRecord(got, want) {
			t.Fatalf("%q: decode %+v %v; encoding/json %+v %v", frame, got, gerr, want, werr)
		}
	})
}
