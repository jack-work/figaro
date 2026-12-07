package store

import (
	"encoding/json"

	"github.com/jack-work/figaro/figwal/xwal"
)

func splitJSONArray(b []byte) ([]json.RawMessage, bool) {
	i := skipJSONSpace(b, 0)
	if i >= len(b) || b[i] != '[' {
		return nil, false
	}
	i = skipJSONSpace(b, i+1)
	if i < len(b) && b[i] == ']' {
		if skipJSONSpace(b, i+1) != len(b) {
			return nil, false
		}
		return []json.RawMessage{}, true
	}
	var out []json.RawMessage
	for {
		start := i
		end, ok := xwal.JSONValueEnd(b, i)
		if !ok || end <= start {
			return nil, false
		}
		row := trimJSONSpaceRight(b[start:end])
		out = append(out, json.RawMessage(row[:len(row):len(row)]))
		i = skipJSONSpace(b, end)
		if i >= len(b) {
			return nil, false
		}
		switch b[i] {
		case ',':
			i = skipJSONSpace(b, i+1)
			if i >= len(b) || b[i] == ']' {
				return nil, false
			}
		case ']':
			if skipJSONSpace(b, i+1) != len(b) {
				return nil, false
			}
			return out, true
		default:
			return nil, false
		}
	}
}

func trimJSONSpaceRight(b []byte) []byte {
	for len(b) > 0 {
		switch b[len(b)-1] {
		case ' ', '\t', '\n', '\r':
			b = b[:len(b)-1]
		default:
			return b
		}
	}
	return b
}

func skipJSONSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func aliasRows[T any](payload []byte, v *T) bool {
	rows, ok := any(v).(*[]json.RawMessage)
	if !ok {
		return false
	}
	parts, ok := splitJSONArray(payload)
	if !ok {
		return false
	}
	*rows = parts
	return true
}
