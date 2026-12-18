package form

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

const RoleStudiesKey = "system.role_studies"

const (
	RolePendingStudyKey    = "runtime.role_studies_pending"
	RoleUnresolvedStudyKey = "runtime.role_studies_unresolved"
)

type DeclaredStudy struct {
	Form  string
	Whole bool
	Keys  []string
}

func RoleStudiesPath(formID string) string { return RoleStudiesKey + "." + formID }

func ShapeRoleStudy() Shape {
	return Shape{Name: "null (the whole form) or a list of keys, as figaro study --keys takes them", check: func(raw json.RawMessage) error {
		_, _, err := decodeStudyKeys(raw)
		return err
	}}
}

func ShapeRoleStudies() Shape {
	return Shape{Name: "object of form id to null or a list of keys", check: func(raw json.RawMessage) error {
		_, err := decodeDeclared(raw)
		return err
	}}
}

func decodeStudyKeys(raw json.RawMessage) (whole bool, keys []string, err error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true, nil, nil
	}
	if json.Unmarshal(raw, &keys) != nil {
		return false, nil, want("null or a list of keys", raw)
	}
	keys = NormalizeStudyKeys(keys)
	if len(keys) == 0 {
		return false, nil, want("null or a non-empty list of keys", raw)
	}
	return false, keys, nil
}

func decodeDeclared(raw json.RawMessage) ([]DeclaredStudy, error) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, want("an object of form id to null or a list of keys", raw)
	}
	out := make([]DeclaredStudy, 0, len(m))
	for f, one := range m {
		whole, keys, err := decodeStudyKeys(one)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, DeclaredStudy{Form: f, Whole: whole, Keys: keys})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Form < out[j].Form })
	return out, nil
}

func DeclaredStudies(s Snapshot) ([]DeclaredStudy, error) {
	raw, ok := s.Get(RoleStudiesKey)
	if !ok {
		return nil, nil
	}
	d, err := decodeDeclared(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", RoleStudiesKey, err)
	}
	return d, nil
}
