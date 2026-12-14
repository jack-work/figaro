package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

func catalogDocument(body io.Reader) (any, error) {
	data, err := io.ReadAll(io.LimitReader(body, (2<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("catalog: read failed")
	}
	if len(data) > 2<<20 {
		return nil, fmt.Errorf("catalog: response exceeds byte budget")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	root, err := catalogJSON(dec, 0)
	if err != nil {
		return nil, fmt.Errorf("catalog: invalid JSON")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("catalog: trailing or oversized response")
	}
	return root, nil
}

func catalogJSON(dec *json.Decoder, depth int) (any, error) {
	if depth > 128 {
		return nil, fmt.Errorf("catalog: JSON nesting exceeds budget")
	}
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("catalog: invalid object key")
			}
			if _, duplicate := obj[name]; duplicate {
				return nil, fmt.Errorf("catalog: duplicate object key")
			}
			value, err := catalogJSON(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[name] = value
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return nil, fmt.Errorf("catalog: incomplete object")
		}
		return obj, nil
	case '[':
		list := []any{}
		for dec.More() {
			value, err := catalogJSON(dec, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return nil, fmt.Errorf("catalog: incomplete array")
		}
		return list, nil
	default:
		return nil, fmt.Errorf("catalog: invalid JSON value")
	}
}
