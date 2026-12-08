package angelus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

var unmarshalerType = reflect.TypeFor[json.Unmarshaler]()

var jsonFieldsOf sync.Map

func jsonFields(t reflect.Type) map[string]reflect.Type {
	if got, ok := jsonFieldsOf.Load(t); ok {
		return got.(map[string]reflect.Type)
	}
	out := map[string]reflect.Type{}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = f.Type
	}
	jsonFieldsOf.Store(t, out)
	return out
}

func fieldFor(fields map[string]reflect.Type, key string) (string, bool) {
	if _, ok := fields[key]; ok {
		return key, true
	}
	folded := rpc.FoldName(key)
	for name := range fields {
		if rpc.FoldName(name) == folded {
			return name, true
		}
	}
	return "", false
}

var errUnreadable = errors.New("unreadable")

func refuseFoldedTwins(raw json.RawMessage, t reflect.Type) error {
	if t := bytes.TrimSpace(raw); len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	err := walkTwins(dec, t, make([]step, 0, 16))
	if err == nil {
		if _, trailing := dec.Token(); trailing != io.EOF {
			err = errUnreadable
		}
	}
	if errors.Is(err, errUnreadable) {
		return errors.New("the request could not be read to check its field names")
	}
	return err
}

func walkTwins(dec *json.Decoder, t reflect.Type, at []step) error {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || reflect.PointerTo(t).Implements(unmarshalerType) {
		return skipValue(dec)
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		tok, err := dec.Token()
		if err != nil {
			return errUnreadable
		}
		if tok != json.Delim('{') {
			return skipRest(dec, tok)
		}
		var fields map[string]reflect.Type
		if t.Kind() == reflect.Struct {
			fields = jsonFields(t)
		}
		var held [8]seenName
		seen := held[:0]
		var index map[string]string
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return errUnreadable
			}
			key, _ := tok.(string)
			name, inner := "\x00"+rpc.FoldName(key), reflect.Type(nil)
			if fields == nil {
				name, inner = key, t.Elem()
			} else if f, ok := fieldFor(fields, key); ok {
				name, inner = f, fields[f]
			}
			if index != nil {
				if prior, twice := index[name]; twice {
					return fmt.Errorf("%s%q and %q name one field; send it once", stepsText(at), prior, key)
				}
				index[name] = key
			} else {
				for _, prior := range seen {
					if prior.name == name {
						return fmt.Errorf("%s%q and %q name one field; send it once", stepsText(at), prior.key, key)
					}
				}
				seen = append(seen, seenName{name: name, key: key})
				if len(seen) == cap(held) {
					index = make(map[string]string, 4*len(seen))
					for _, p := range seen {
						index[p.name] = p.key
					}
				}
			}
			if err := walkTwins(dec, inner, append(at, step{key: key})); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return errUnreadable
		}
		return nil
	case reflect.Slice, reflect.Array:
		tok, err := dec.Token()
		if err != nil {
			return errUnreadable
		}
		if tok != json.Delim('[') {
			return skipRest(dec, tok)
		}
		for i := 0; dec.More(); i++ {
			if err := walkTwins(dec, t.Elem(), append(at, step{index: i, item: true})); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return errUnreadable
		}
		return nil
	}
	return skipValue(dec)
}

type seenName struct{ name, key string }

type step struct {
	key   string
	index int
	item  bool
}

func stepsText(at []step) string {
	var b strings.Builder
	for _, s := range at {
		if s.item {
			b.WriteString(strconv.Itoa(s.index))
		} else {
			b.WriteString(s.key)
		}
		b.WriteByte('.')
	}
	return b.String()
}

func skipValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return errUnreadable
	}
	return skipRest(dec, tok)
}

func skipRest(dec *json.Decoder, tok json.Token) error {
	if d, open := tok.(json.Delim); !open || d == '}' || d == ']' {
		return nil
	}
	for depth := 1; depth > 0; {
		tok, err := dec.Token()
		if err != nil {
			return errUnreadable
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
	}
	return nil
}

func refusingTopLevelTwins(method string, next jkrpc.HandlerFunc) jkrpc.HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		if err := refuseFoldedTwins(params, reflect.TypeFor[idKeys]()); err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		if key, ok := misspelledIDKey(params); ok {
			return nil, fmt.Errorf("%s: %q is read as an id key only spelled exactly; send it in lower case", method, key)
		}
		return next(ctx, params)
	}
}

type idKeys struct {
	FigaroID string `json:"figaro_id"`
	FormID   string `json:"form_id"`
	RoleID   string `json:"role_id"`
	Against  string `json:"against"`
	Prefer   string `json:"prefer"`
	Under    string `json:"under"`
}

func misspelledIDKey(params json.RawMessage) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", false
	}
	fields := jsonFields(reflect.TypeFor[idKeys]())
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return "", false
		}
		key, _ := tok.(string)
		if name, ok := fieldFor(fields, key); ok && name != key {
			return key, true
		}
		if skipValue(dec) != nil {
			return "", false
		}
	}
	return "", false
}

func reencoded(orig json.RawMessage, req any) (json.RawMessage, error) {
	next, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var was, now map[string]json.RawMessage
	if err := json.Unmarshal(orig, &was); err != nil || len(was) == 0 {
		return next, nil
	}
	if err := json.Unmarshal(next, &now); err != nil {
		return next, nil
	}
	t := reflect.TypeOf(req)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fields := jsonFields(t)
	for k, v := range was {
		if _, named := fieldFor(fields, k); !named {
			now[k] = v
		}
	}
	return json.Marshal(now)
}

func editRequest[T any](params json.RawMessage, edit func(*T) error) (json.RawMessage, error) {
	var req T
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if err := edit(&req); err != nil {
		return nil, err
	}
	return reencoded(params, &req)
}
