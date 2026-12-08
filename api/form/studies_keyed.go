package form

import (
	"encoding/json"
	"strings"
)

var StudiesKeyed = Chain(
	ListToSet(StudiesKey, StudiesKey, json.RawMessage("true")),
	ListToSet("system.studies", StudiesKey, json.RawMessage("true")),
	studyKeyListsToLeaves,
	wholeFormStudiesGetStarStar,
)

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
	set := map[string]json.RawMessage{}
	for _, fid := range Studies(s) {
		if len(StudyGlobs(s, fid)) == 0 {
			set[StudyGlobPath(fid, WholeFormGlob)] = json.RawMessage("true")
		}
	}
	if len(set) == 0 {
		return Patch{}, ""
	}
	return Build(s, set, nil), ""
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
