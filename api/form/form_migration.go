package form

import "encoding/json"

type FormTransform func(Snapshot) (Patch, string)

func MoveKey(from, to string) FormTransform {
	return func(s Snapshot) (Patch, string) {
		raw, ok := s.Get(from)
		if !ok {
			return Patch{}, ""
		}
		if s.Has(to) {
			return Patch{}, from + " beside " + to + ": left in place"
		}
		return Build(s, map[string]json.RawMessage{to: raw}, []string{from}), ""
	}
}

func ListToSet(listKey, setKey string, leaf json.RawMessage) FormTransform {
	return func(s Snapshot) (Patch, string) {
		raw, ok := s.Get(listKey)
		if !ok {
			return Patch{}, ""
		}
		var items []string
		if json.Unmarshal(raw, &items) != nil {
			if listKey == setKey && ShapeObject().Check(raw) == nil {
				return Patch{}, ""
			}
			return Patch{}, listKey + " is neither a list of strings nor a set: left in place"
		}
		set := map[string]json.RawMessage{}
		for _, it := range items {
			if it != "" {
				set[it] = leaf
			}
		}
		obj, err := json.Marshal(set)
		if err != nil {
			return Patch{}, listKey + ": " + err.Error()
		}
		var remove []string
		if listKey != setKey {
			remove = []string{listKey}
		}
		if listKey != setKey && s.Has(setKey) {
			return Patch{}, listKey + " beside " + setKey + ": left in place"
		}
		return Build(s, map[string]json.RawMessage{setKey: obj}, remove), ""
	}
}

func Chain(ts ...FormTransform) FormTransform {
	return func(s Snapshot) (Patch, string) {
		var out Patch
		var notes []string
		for _, t := range ts {
			p, note := t(s)
			if note != "" {
				notes = append(notes, note)
			}
			if p.IsIdentity() {
				continue
			}
			s = s.Apply(p)
			out = Merge(out, p)
		}
		return out, joinNotes(notes)
	}
}

func joinNotes(notes []string) string {
	out := ""
	for i, n := range notes {
		if i > 0 {
			out += "; "
		}
		out += n
	}
	return out
}
