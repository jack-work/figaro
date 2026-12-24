package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

// Durable forms, step 1 (proposals/durable-forms.md): the form's one writer
// enforces the placement fence that step 0's clients only promised to honour.
// A mover writes these keys; every other write is a data write.
const (
	PlaceKey      = "place"
	PlaceLockKey  = PlaceKey + ".lock"
	PlaceMovedKey = PlaceKey + ".moved"
)

// ErrFormMoving refuses a data write while a live fence holds the form; the
// caller backs off and retries.
var ErrFormMoving = errors.New("form moving")

// ErrFormMovedAway refuses a data write to the old owner after the cut, for
// good. It is not an ErrFormMoved: the store's own re-read loops retry that
// version race, and this one never clears. Its text still reads "form moved",
// so a client that re-reads on that text finds the tombstone and forwards.
var ErrFormMovedAway = errors.New("form moved away")

// placeNow is the fence's clock (a test seam).
var placeNow = time.Now

type placeLock struct {
	To    string  `json:"to"`
	Epoch uint64  `json:"epoch"`
	Until float64 `json:"until"` // unix seconds
}

type placeMoved struct {
	To    string `json:"to"`
	Form  string `json:"form"`
	Epoch uint64 `json:"epoch"`
}

// placementOnly: every key the patch touches is under place.
func placementOnly(p message.Patch) bool {
	for _, ent := range p.Entries() {
		if ent.Key != PlaceKey && !strings.HasPrefix(ent.Key, PlaceKey+".") {
			return false
		}
	}
	return true
}

// checkPlace judges a data write against the form's placement keys: after the
// cut (place.moved) every data write is refused for good; under a live fence
// (place.lock whose until is ahead) it is refused as retryable. A lock that has
// expired, or that does not parse, is no fence: the move rolled back. Writes
// that touch only place.* (the mover's lock, cut, rollback and tombstone) pass.
func checkPlace(snap form.Snapshot, patch message.Patch) error {
	if placementOnly(patch) {
		return nil
	}
	if raw, ok := snap.Get(PlaceMovedKey); ok {
		var m placeMoved
		_ = json.Unmarshal(raw, &m)
		return fmt.Errorf("%w: to %s (form %s) at epoch %d: write there", ErrFormMovedAway, m.To, m.Form, m.Epoch)
	}
	if raw, ok := snap.Get(PlaceLockKey); ok {
		var l placeLock
		if json.Unmarshal(raw, &l) == nil && l.Until*1000 > float64(placeNow().UnixMilli()) {
			return fmt.Errorf("%w: to %s (epoch %d): retry", ErrFormMoving, l.To, l.Epoch)
		}
	}
	return nil
}
