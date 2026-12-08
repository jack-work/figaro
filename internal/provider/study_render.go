package provider

// Provider-neutral rendering of studied forms' transitions as reminder texts.

import (
	"encoding/json"
	"sort"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

// StudyReminderTexts is deterministic: its bytes land in the per-LT cache.
func StudyReminderTexts(msg message.Message, bound form.Snapshot) []string {
	var out []string
	var incantation form.StudyIncantation
	limits := form.DeltaLimits{KeyBytes: -1, TotalBytes: -1}
	declared := bound
	if msg.Study != nil || len(msg.StudyPatches) > 0 {
		incantation = form.ReadStudyIncantation(bound)
		// Point-in-time limits, so a cold retranslation reproduces the bytes.
		limits = form.ReadDeltaLimits(bound)
		for _, p := range msg.Patches {
			declared = declared.Apply(p)
		}
	}
	// The began mark carries the baseline state; no separate fold block is
	// emitted for the same form at the same stamp.
	begun := ""
	if msg.Study != nil {
		body := map[string]any{"form": msg.Study.FormID, "observing": msg.Study.Began}
		if say := incantation.OnStudy; say != "" && msg.Study.Began {
			body["say"] = say
		}
		if say := incantation.OnDrop; say != "" && !msg.Study.Began {
			body["say"] = say
		}
		if msg.Study.Began {
			if v, ok := msg.StudyAt[msg.Study.FormID]; ok {
				body["version"] = v
			}
			if fold := studyFold(msg.Study.FormID, msg.StudyPatches[msg.Study.FormID], form.StudyKeys(declared, msg.Study.FormID), limits); fold != nil {
				if set, ok := fold["set"]; ok {
					body["state"] = set
				}
				if rm, ok := fold["removed"]; ok {
					body["removed"] = rm
				}
				if fold[cutMark] == true && incantation.OnTruncate != "" {
					body["say"] = incantation.OnTruncate
					if n, ok := fold[elidedCount]; ok {
						body["elided"] = n
					}
				}
				begun = msg.Study.FormID
			}
		}
		out = append(out, studyBlock("study", body))
	}
	if len(msg.StudyPatches) > 0 {
		fids := make([]string, 0, len(msg.StudyPatches))
		for fid := range msg.StudyPatches {
			fids = append(fids, fid)
		}
		sort.Strings(fids)
		for _, fid := range fids {
			if fid == begun {
				continue // its state rode the mark
			}
			if body := studyFold(fid, msg.StudyPatches[fid], form.StudyKeys(declared, fid), limits); body != nil {
				if v, ok := msg.StudyAt[fid]; ok {
					body["version"] = v
				}
				switch {
				case body[cutMark] == true && incantation.OnTruncate != "":
					// The phrase replaces the fixed elision note: the count stays.
					body["say"] = incantation.OnTruncate
					if n, ok := body[elidedCount]; ok {
						body["elided"] = n
					} else {
						delete(body, "elided")
					}
				case incantation.OnUpdate != "":
					body["say"] = incantation.OnUpdate
				}
				delete(body, cutMark)
				delete(body, elidedCount)
				out = append(out, studyBlock("study:"+fid, body))
			}
		}
	}
	return out
}

// cutMark and elidedCount ride a fold to its caller and are never rendered.
const (
	cutMark     = "\x00cut"
	elidedCount = "\x00elided"
)

func studyBlock(name string, body any) string {
	b, err := json.Marshal(body)
	if err != nil {
		return ""
	}
	return Reminder(name, string(b))
}

// studyFold is nil when nothing readable changed.
func studyFold(fid string, patches []message.Patch, keys []string, limits form.DeltaLimits) map[string]any {
	set := map[string]json.RawMessage{}
	removed := map[string]bool{}
	changes := 0
	dead := false
	for _, p := range patches {
		if p.IsIdentity() {
			continue
		}
		if len(keys) == 0 || touchesShown(p, keys) {
			changes++
		}
		for _, ent := range p.Entries() {
			k, v := ent.Key, ent.New
			if ent.IsRemoval() {
				continue
			}
			// The one system key a reader is owed: a studied form's death is
			// reported in band.
			if k == form.KeyLibrettoAlive {
				var alive bool
				if json.Unmarshal(v, &alive) == nil && !alive {
					dead = true
				}
				continue
			}
			if !form.StudyKeyShown(k, keys) {
				continue
			}
			set[k] = v
			delete(removed, k)
		}
		for _, ent := range p.Entries() {
			if !ent.IsRemoval() {
				continue
			}
			k := ent.Key
			if !form.StudyKeyShown(k, keys) {
				continue
			}
			removed[k] = true
			delete(set, k)
		}
	}
	if len(set) == 0 && len(removed) == 0 && !dead {
		return nil
	}
	body := map[string]any{"changes": changes}
	if dead {
		body["exists"] = false
	}
	if len(set) > 0 {
		// Keys are spent in sorted order: the per-LT cache makes whichever
		// rendering ran first permanent.
		names := make([]string, 0, len(set))
		for k := range set {
			names = append(names, k)
		}
		sort.Strings(names)
		shown := map[string]json.RawMessage{}
		spent, elided := 0, 0
		if limits.CountAll {
			// The removed list rides the same block: it is spent first.
			for k := range removed {
				spent += len(k) + 3 // "k",
			}
		}
		anyCut := false
		for _, k := range names {
			v := set[k]
			cut, wasCut := form.TruncateUTF8(string(v), limits.KeyBytes)
			if wasCut {
				anyCut = true
				// A cut value is no longer valid JSON; it rides as a string.
				if q, err := json.Marshal(cut); err == nil {
					v = q
				}
			}
			cost := len(v)
			if limits.CountAll {
				cost += len(k) + 4 // "k":v,
			}
			if limits.TotalBytes > 0 && spent > 0 && spent+cost > limits.TotalBytes {
				elided++
				continue
			}
			shown[k] = v
			spent += cost
		}
		body["set"] = shown
		if note := form.EllipsisNote(fid, elided); note != "" {
			body["elided"] = note
			body[elidedCount] = elided
		}
		if elided > 0 || anyCut {
			body[cutMark] = true
		}
	}
	if len(removed) > 0 {
		keys := make([]string, 0, len(removed))
		for k := range removed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		body["removed"] = keys
	}
	return body
}

func touchesShown(p message.Patch, keys []string) bool {
	for _, ent := range p.Entries() {
		if form.StudyKeyShown(ent.Key, keys) {
			return true
		}
	}
	return false
}
