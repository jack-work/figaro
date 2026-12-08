package angelus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"unicode"
	"unicode/utf8"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

func refusingFoldedTwins(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	if method != rpc.MethodQua && method != rpc.MethodSet {
		return next
	}
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		if err := refuseFoldedTwins(params, method == rpc.MethodQua); err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		return next(ctx, params)
	}
}

func refuseFoldedTwins(params json.RawMessage, intoForm bool) error {
	trimmed := bytes.TrimSpace(params)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var top map[string]json.RawMessage
	if err := refuseTwinKeys(trimmed, &top); err != nil {
		return err
	}
	if !intoForm {
		return nil
	}
	for k, v := range top {
		if foldJSONName(k) != "FORM" {
			continue
		}
		if v = bytes.TrimSpace(v); len(v) > 0 && v[0] == '{' {
			if err := refuseTwinKeys(v, nil); err != nil {
				return fmt.Errorf("in %s: %w", k, err)
			}
		}
	}
	return nil
}

func refuseTwinKeys(object []byte, values *map[string]json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(object))
	if _, err := dec.Token(); err != nil {
		return nil
	}
	seen := map[string]string{}
	if values != nil {
		*values = map[string]json.RawMessage{}
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil
		}
		key, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil
		}
		folded := foldJSONName(key)
		if first, twin := seen[folded]; twin {
			return fmt.Errorf("params carry %q and %q, which name one field: send it once", first, key)
		}
		seen[folded] = key
		if values != nil {
			(*values)[key] = v
		}
	}
	return nil
}

func foldJSONName(name string) string {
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
