package form

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const StudyKeysKey = "system.study_keys"
const KeyLibrettoAlive = "system.libretto.alive"

const KeyMovedTo = "system.libretto.moved_to"

const studyGlobLeaf = "$"

const WholeFormGlob = "**"

func StudyPath(sourceFormID string) string { return StudiesKey + "." + sourceFormID }

func StudyGlobPath(sourceFormID, glob string) string {
	return StudyKeysKey + "." + sourceFormID + "." + glob + "." + studyGlobLeaf
}

func Studies(snap KeyGetter) []string {
	raw, ok := snap.Get(StudiesKey)
	if !ok {
		return nil
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var ids []string
	for id, v := range entries {
		if string(v) == "true" && OneSegmentID(id) && len(StudyGlobs(snap, id)) > 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

var ErrStudiesUnread = errors.New("the studies are kept in a shape this figaro does not read")

func ReadStudies(snap Snapshot) ([]string, error) {
	if old, ok := LegacyName(StudiesKey); ok && snap.Has(old) && !snap.Has(StudiesKey) {
		return nil, fmt.Errorf("%w: %s", ErrStudiesUnread, old)
	}
	for _, key := range []string{StudiesKey, StudyKeysKey} {
		if raw, ok := snap.Get(key); ok && ShapeObject().Check(raw) != nil {
			return nil, fmt.Errorf("%w: %s", ErrStudiesUnread, key)
		}
	}
	if p, _ := StudiesKeyed(snap); !p.IsIdentity() {
		return nil, ErrStudiesUnread
	}
	return Studies(snap), nil
}

func OneSegmentID(id string) bool {
	return id != "" && !strings.ContainsAny(id, ".[]")
}

func StudyGlobs(snap KeyGetter, sourceFormID string) []string {
	raw, ok := snap.Get(StudyKeysKey + "." + sourceFormID)
	if !ok {
		return nil
	}
	var tree map[string]json.RawMessage
	if json.Unmarshal(raw, &tree) != nil {
		return nil
	}
	var globs []string
	collectGlobLeaves(tree, nil, &globs)
	slices.Sort(globs)
	return globs
}

func collectGlobLeaves(tree map[string]json.RawMessage, prefix []string, out *[]string) {
	for seg, v := range tree {
		if seg == studyGlobLeaf {
			if string(v) == "true" && len(prefix) > 0 {
				*out = append(*out, strings.Join(prefix, "."))
			}
			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(v, &sub) == nil {
			collectGlobLeaves(sub, append(append([]string(nil), prefix...), seg), out)
		}
	}
}

func StudyKeys(snap KeyGetter, sourceFormID string) []string {
	if raw, ok := snap.Get(StudyKeysKey + "." + sourceFormID); ok {
		var listed []string
		if json.Unmarshal(raw, &listed) == nil {
			return NormalizeStudyKeys(listed)
		}
	}
	globs := StudyGlobs(snap, sourceFormID)
	if slices.Contains(globs, WholeFormGlob) {
		return nil
	}
	return globs
}

func StudyGlobsFor(keys []string) []string {
	keys = NormalizeStudyKeys(keys)
	if len(keys) == 0 {
		return []string{WholeFormGlob}
	}
	return keys
}

func NormalizeStudyKeys(keys []string) []string {
	var out []string
	for _, k := range keys {
		k = strings.Trim(strings.TrimSpace(k), ".")
		if k != "" {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func StudyKeyShown(key string, keys []string) bool {
	if len(keys) == 0 {
		return !HarnessKey(key)
	}
	for _, p := range keys {
		if key == p || strings.HasPrefix(key, p+".") {
			return true
		}
		if strings.Contains(p, "*") && globShows(p, key) {
			return true
		}
	}
	return false
}

func TouchesStudyKeys(p Patch, keys []string) bool {
	if len(keys) == 0 {
		return true
	}
	for _, ent := range p.Entries() {
		if StudyKeyShown(ent.Key, keys) {
			return true
		}
	}
	return false
}

func globShows(pattern, key string) bool {
	segs := strings.Split(key, ".")
	for i := len(segs); i > 0; i-- {
		if KeyGlobMatch(pattern, strings.Join(segs[:i], ".")) {
			return true
		}
	}
	return false
}
