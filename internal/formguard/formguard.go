package formguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"

	"github.com/jack-work/figaro/api/form"
)

var ErrGuard = errors.New("form: a guard refused the write")

type Guard struct {
	Key     string
	Present bool
	Equal   json.RawMessage
	Below   uint64
	Absent  bool
}

func Check(patched, present form.Snapshot, guards []Guard) error {
	for _, g := range guards {
		snap := patched
		if g.Present {
			snap = present
		}
		raw, ok := snap.Get(g.Key)
		if g.Absent && ok {
			return fmt.Errorf("%w: %s is present", ErrGuard, g.Key)
		}
		if g.Equal != nil && (!ok || !SameJSON(raw, g.Equal)) {
			return fmt.Errorf("%w: %s is not %s", ErrGuard, g.Key, g.Equal)
		}
		if g.Below != 0 {
			var n uint64
			if ok {
				v, err := strconv.ParseUint(string(raw), 10, 64)
				if err != nil {
					return fmt.Errorf("%w: %s is not a count", ErrGuard, g.Key)
				}
				n = v
			}
			if n >= g.Below {
				return fmt.Errorf("%w: %s is %d, not below %d", ErrGuard, g.Key, n, g.Below)
			}
		}
	}
	return nil
}

func SameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
