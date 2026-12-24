package store

import "errors"

// Durable forms, step 1 (proposals/durable-forms.md): placement keys a mover
// writes on a form it moves between stores.
const (
	PlaceLockKey  = "place.lock"
	PlaceMovedKey = "place.moved"
)

// ErrFormMoving refuses a data write while a live fence holds the form; the
// caller backs off and retries.
var ErrFormMoving = errors.New("form moving")

// ErrFormMovedAway refuses a data write to the old owner after the cut. It is
// an ErrFormMoved, so a client that re-reads on "form moved" finds the
// tombstone and forwards.
var ErrFormMovedAway = errors.New("form moved away")
