package angelus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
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
	for name := range fields {
		if strings.EqualFold(name, key) {
			return name, true
		}
	}
	return "", false
}

func objectMembers(raw json.RawMessage) ([]string, []json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, nil, false
	}
	var keys []string
	var vals []json.RawMessage
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, false
		}
		keys = append(keys, key)
		vals = append(vals, v)
	}
	return keys, vals, true
}

func refuseFoldedTwins(raw json.RawMessage, t reflect.Type, at string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(unmarshalerType) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		keys, vals, ok := objectMembers(raw)
		if !ok {
			return nil
		}
		fields := jsonFields(t)
		seen := map[string]string{}
		for i, k := range keys {
			name, ok := fieldFor(fields, k)
			if !ok {
				name = "\x00" + k
			}
			if prior, twice := seen[name]; twice {
				return fmt.Errorf("%s%q and %q name the same field; send it once", at, prior, k)
			}
			seen[name] = k
			if ok {
				if err := refuseFoldedTwins(vals[i], fields[name], at+name+"."); err != nil {
					return err
				}
			}
		}
	case reflect.Map:
		keys, vals, ok := objectMembers(raw)
		if !ok {
			return nil
		}
		seen := map[string]bool{}
		for i, k := range keys {
			if seen[k] {
				return fmt.Errorf("%s%q appears twice; send it once", at, k)
			}
			seen[k] = true
			if err := refuseFoldedTwins(vals[i], t.Elem(), at+k+"."); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return nil
		}
		for i, item := range items {
			if err := refuseFoldedTwins(item, t.Elem(), fmt.Sprintf("%s%d.", at, i)); err != nil {
				return err
			}
		}
	}
	return nil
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
