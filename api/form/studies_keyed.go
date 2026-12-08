package form

import (
	"encoding/json"
	"strings"
)

var StudiesKeyed = Chain(
	ListToSet(StudiesKey, StudiesKey, json.RawMessage("true")),
	ListToSet("system.studies", StudiesKey, json.RawMessage("true")),
	endMalformedStudies,
	studyKeyListsToLeaves,
	wholeFormStudiesGetStarStar,
)

func endMalformedStudies(s Snapshot) (Patch, string) {
	set := map[string]json.RawMessage{}
	var notes []string
	for _, key := range []string{StudiesKey, StudyKeysKey} {
		raw, ok := s.Get(key)
		if !ok {
			continue
		}
		var members map[string]json.RawMessage
		if json.Unmarshal(raw, &members) != nil {
			continue
		}
		kept := map[string]json.RawMessage{}
		for id, v := range members {
			if OneSegmentID(id) {
				kept[id] = v
				continue
			}
			if key == StudiesKey {
				notes = append(notes, "study of "+id+" ended: not a form id")
			} else {
				notes = append(notes, StudyKeysKey+" for "+id+" removed: not a form id")
			}
		}
		if len(kept) == len(members) {
			continue
		}
		obj, err := json.Marshal(kept)
		if err != nil {
			notes = append(notes, err.Error())
			continue
		}
		set[key] = obj
	}
	if len(set) == 0 {
		return Patch{}, joinNotes(notes)
	}
	return Build(s, set, nil), joinNotes(notes)
}

func studyKeyListsToLeaves(s Snapshot) (Patch, string) {
	raw, ok := s.Get(StudyKeysKey)
	if !ok {
		return Patch{}, ""
	}
	var all map[string]json.RawMessage
	if json.Unmarshal(raw, &all) != nil {
		return Patch{}, StudyKeysKey + " is not an object: left in place"
	}
	set := map[string]json.RawMessage{}
	var remove []string
	var notes []string
	for fid, v := range all {
		if !OneSegmentID(fid) {
			continue
		}
		var globs []string
		if json.Unmarshal(v, &globs) != nil {
			var one string
			switch {
			case json.Unmarshal(v, &one) == nil:
				globs = []string{one}
			case ShapeObject().Check(v) == nil:
				continue
			default:
				notes = append(notes, "study of "+fid+" ended: "+StudyKeysKey+"."+fid+" is "+string(v)+", not a glob list")
				remove = append(remove, StudyPath(fid), StudyKeysKey+"."+fid)
				continue
			}
		}
		tree := map[string]any{}
		for _, g := range NormalizeStudyKeys(globs) {
			if containsSegment(g, studyGlobLeaf) {
				notes = append(notes, StudyKeysKey+"."+fid+": glob "+g+" carries a '$' segment: dropped")
				continue
			}
			putLeaf(tree, strings.Split(g, "."))
		}
		if len(tree) == 0 {
			notes = append(notes, "study of "+fid+" ended: none of its globs survive, and a study with none would show the whole form")
			remove = append(remove, StudyPath(fid), StudyKeysKey+"."+fid)
			continue
		}
		obj, err := json.Marshal(tree)
		if err != nil {
			notes = append(notes, err.Error())
			continue
		}
		set[StudyKeysKey+"."+fid] = obj
	}
	if len(set) == 0 && len(remove) == 0 {
		return Patch{}, joinNotes(notes)
	}
	return Build(s, set, remove), joinNotes(notes)
}

func wholeFormStudiesGetStarStar(s Snapshot) (Patch, string) {
	raw, ok := s.Get(StudiesKey)
	if !ok {
		return Patch{}, ""
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return Patch{}, ""
	}
	keysRaw, hasKeys := s.Get(StudyKeysKey)
	if hasKeys && ShapeObject().Check(keysRaw) != nil {
		return Patch{}, StudyKeysKey + " is not an object: no study is given **"
	}
	set := map[string]json.RawMessage{}
	var remove []string
	var notes []string
	for fid, v := range entries {
		if string(v) != "true" || !OneSegmentID(fid) || len(StudyGlobs(s, fid)) > 0 {
			continue
		}
		if _, held := s.Get(StudyKeysKey + "." + fid); held {
			notes = append(notes, "study of "+fid+" ended: its keys hold no glob, and a study with none would show the whole form")
			remove = append(remove, StudyPath(fid), StudyKeysKey+"."+fid)
			continue
		}
		set[StudyGlobPath(fid, WholeFormGlob)] = json.RawMessage("true")
	}
	if len(set) == 0 && len(remove) == 0 {
		return Patch{}, joinNotes(notes)
	}
	return Build(s, set, remove), joinNotes(notes)
}

func putLeaf(tree map[string]any, segs []string) {
	for _, seg := range segs {
		next, ok := tree[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			tree[seg] = next
		}
		tree = next
	}
	tree[studyGlobLeaf] = true
}

func containsSegment(path, seg string) bool {
	for _, s := range strings.Split(path, ".") {
		if s == seg {
			return true
		}
	}
	return false
}
