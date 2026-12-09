package xwal

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/jack-work/figaro/figwal/segment"
)

type frameObj struct {
	M   uint64            `json:"m"`
	P   json.RawMessage   `json:"p,omitempty"`
	P64 *string           `json:"p64,omitempty"`
	T   int64             `json:"t,omitempty"`
	X   json.RawMessage   `json:"x,omitempty"`
	C   map[string]uint64 `json:"c,omitempty"`
}

type Record struct {
	ChannelLT uint64
	MainLT    uint64
	Payload   []byte
	Meta      []byte
	TS        int64
	Cursors   map[string]uint64
}

func embedJSON(b []byte) json.RawMessage {
	if len(b) == 0 {
		return nil
	}
	if json.Valid(b) {
		return json.RawMessage(b)
	}
	q, _ := json.Marshal(string(b))
	return json.RawMessage(q)
}

func encodeChannelFrame(mainLT uint64, payload, meta []byte, opaque bool, ts int64) []byte {
	return encodeStampedFrame(mainLT, payload, meta, opaque, nil, ts)
}

func encodeStampedFrame(mainLT uint64, payload, meta []byte, opaque bool, cursors map[string]uint64, ts int64) []byte {
	o := frameObj{M: mainLT, C: cursors, T: ts}
	if opaque {
		encoded := base64.StdEncoding.EncodeToString(payload)
		o.P64 = &encoded
	} else {
		o.P = embedJSON(payload)
		if len(o.P) == 0 {
			o.P = json.RawMessage("null")
		}
	}
	o.X = embedJSON(meta)
	b, _ := json.Marshal(o)
	return b
}

func verifiesReads(codec segment.SegmentCodec) bool {
	v, ok := codec.(interface{ VerifiesOnRead() bool })
	return ok && v.VerifiesOnRead()
}

func decodeFrame(f []byte) (uint64, []byte, error) {
	if m, p, _, _, ok := fastDecodeFrame(f, false); ok {
		return m, p, nil
	}
	var o frameObj
	if err := json.Unmarshal(f, &o); err != nil {
		return 0, nil, fmt.Errorf("xwal: decode frame: %w", err)
	}
	payload, err := o.payload()
	if err != nil {
		return 0, nil, err
	}
	return o.M, payload, nil
}

func decodeRecordFrom(channelLT uint64, f []byte, verified bool) (Record, error) {
	if m, p, x, ts, c, ok := fastDecodeStampedFrame(f, verified); ok {
		return Record{ChannelLT: channelLT, MainLT: m, Payload: p, Meta: x, TS: ts, Cursors: c}, nil
	}
	var o frameObj
	if err := json.Unmarshal(f, &o); err != nil {
		return Record{}, fmt.Errorf("xwal: decode frame: %w", err)
	}
	payload, err := o.payload()
	if err != nil {
		return Record{}, err
	}
	return Record{ChannelLT: channelLT, MainLT: o.M, Payload: payload, Meta: o.X, TS: o.T, Cursors: o.C}, nil
}

func (o frameObj) payload() ([]byte, error) {
	if o.P64 == nil {
		return o.P, nil
	}
	payload, err := base64.StdEncoding.DecodeString(*o.P64)
	if err != nil {
		return nil, fmt.Errorf("xwal: decode opaque payload: %w", err)
	}
	return payload, nil
}

func decodeMainLT(f []byte, verified bool) (uint64, error) {
	if m, ok := fastDecodeMainLT(f, verified); ok {
		return m, nil
	}
	var o struct {
		M uint64 `json:"m"`
	}
	if err := json.Unmarshal(f, &o); err != nil {
		return 0, fmt.Errorf("xwal: decode frame: %w", err)
	}
	return o.M, nil
}

func fastDecodeMainLT(f []byte, verified bool) (uint64, bool) {
	const prefix = `{"m":`
	if len(f) <= len(prefix) || string(f[:len(prefix)]) != prefix || !(verified || json.Valid(f)) {
		return 0, false
	}
	i := len(prefix)
	start := i
	var mainLT uint64
	for i < len(f) && f[i] >= '0' && f[i] <= '9' {
		d := uint64(f[i] - '0')
		if mainLT > (^uint64(0)-d)/10 {
			return 0, false
		}
		mainLT = mainLT*10 + d
		i++
	}
	return mainLT, i > start && i < len(f) && f[i] == ','
}

func fastDecodeFrame(f []byte, verified bool) (uint64, []byte, []byte, int64, bool) {
	m, p, x, ts, stamped, ok := fastDecodeStampedFrame(f, verified)
	if !ok || stamped != nil {
		return 0, nil, nil, 0, false
	}
	return m, p, x, ts, true
}

func fastDecodeStampedFrame(f []byte, verified bool) (mainLT uint64, payload, meta []byte, ts int64, cursors map[string]uint64, ok bool) {
	if len(f) < 2 || f[0] != '{' || f[len(f)-1] != '}' || !(verified || json.Valid(f)) {
		return 0, nil, nil, 0, nil, false
	}
	seen := map[string]bool{}
	var opaque []byte
	i := 1
	for {
		key, at, found := frameKey(f, i)
		if !found || seen[key] {
			return 0, nil, nil, 0, nil, false
		}
		seen[key] = true
		end, found := jsonValueEnd(f, at)
		if !found {
			return 0, nil, nil, 0, nil, false
		}
		value := f[at:end]
		if (key == "p" || key == "x") && paddedJSON(value) {
			return 0, nil, nil, 0, nil, false
		}
		switch key {
		case "m":
			if mainLT, found = frameUint(value); !found {
				return 0, nil, nil, 0, nil, false
			}
		case "t":
			n, found := frameUint(value)
			if !found || n > 1<<63-1 {
				return 0, nil, nil, 0, nil, false
			}
			ts = int64(n)
		case "p":
			payload = value
		case "p64":
			opaque = value
		case "x":
			meta = value
		case "c":
			if value[0] != '{' || json.Unmarshal(value, &cursors) != nil || cursors == nil {
				return 0, nil, nil, 0, nil, false
			}
		default:
			return 0, nil, nil, 0, nil, false
		}
		if end == len(f)-1 {
			break
		}
		if f[end] != ',' {
			return 0, nil, nil, 0, nil, false
		}
		i = end + 1
	}
	if !seen["m"] || seen["p"] == seen["p64"] {
		return 0, nil, nil, 0, nil, false
	}
	if opaque != nil {
		if len(opaque) < 2 || opaque[0] != '"' || opaque[len(opaque)-1] != '"' {
			return 0, nil, nil, 0, nil, false
		}
		decoded := make([]byte, base64.StdEncoding.DecodedLen(len(opaque)-2))
		n, err := base64.StdEncoding.Decode(decoded, opaque[1:len(opaque)-1])
		if err != nil {
			return 0, nil, nil, 0, nil, false
		}
		payload = decoded[:n]
	}
	return mainLT, payload, meta, ts, cursors, true
}

func frameKey(f []byte, at int) (key string, valueAt int, ok bool) {
	if at >= len(f) || f[at] != '"' {
		return "", 0, false
	}
	for i := at + 1; i < len(f); i++ {
		switch f[i] {
		case '\\':
			return "", 0, false
		case '"':
			if i+1 >= len(f) || f[i+1] != ':' {
				return "", 0, false
			}
			return string(f[at+1 : i]), i + 2, true
		}
	}
	return "", 0, false
}

func frameUint(v []byte) (uint64, bool) {
	if len(v) == 0 || len(v) > 1 && v[0] == '0' {
		return 0, false
	}
	var n uint64
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if n > (^uint64(0)-d)/10 {
			return 0, false
		}
		n = n*10 + d
	}
	return n, true
}

func paddedJSON(v []byte) bool {
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	return len(v) == 0 || isSpace(v[0]) || isSpace(v[len(v)-1])
}

func JSONValueEnd(b []byte, start int) (int, bool) { return jsonValueEnd(b, start) }

func jsonValueEnd(b []byte, start int) (int, bool) {
	if start >= len(b) {
		return 0, false
	}
	switch b[start] {
	case '"':
		for i := start + 1; i < len(b); i++ {
			switch b[i] {
			case '\\':
				i++
			case '"':
				return i + 1, true
			}
		}
		return 0, false
	case '{', '[':
		depth := 0
		inString := false
		for i := start; i < len(b); i++ {
			if inString {
				switch b[i] {
				case '\\':
					i++
				case '"':
					inString = false
				}
				continue
			}
			switch b[i] {
			case '"':
				inString = true
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
		}
		return 0, false
	default:
		for i := start; i < len(b); i++ {
			if b[i] == ',' || b[i] == '}' || b[i] == ']' {
				return i, i > start
			}
		}
		return 0, false
	}
}
