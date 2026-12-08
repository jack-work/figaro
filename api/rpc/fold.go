package rpc

import (
	"encoding/json"
	"unicode"
	"unicode/utf8"
)

func FoldName(name string) string {
	out := make([]byte, 0, len(name))
	for _, r := range name {
		if r < utf8.RuneSelf {
			if 'a' <= r && r <= 'z' {
				r -= 'a' - 'A'
			}
			out = append(out, byte(r))
			continue
		}
		out = utf8.AppendRune(out, smallestFold(r))
	}
	return string(out)
}

func smallestFold(r rune) rune {
	for {
		r2 := unicode.SimpleFold(r)
		if r2 <= r {
			return r2
		}
		r = r2
	}
}

func DropFolded(fields map[string]json.RawMessage, names ...string) {
	for k := range fields {
		for _, name := range names {
			if FoldName(k) == FoldName(name) {
				delete(fields, k)
				break
			}
		}
	}
}
