package formguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

var ErrGuard = errors.New("form: a guard refused the write")

type Guard struct {
	Key     string
	Prefix  bool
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
		if g.Prefix {
			if err := checkPrefix(snap, g); err != nil {
				return err
			}
			continue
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

func checkPrefix(snap form.Snapshot, g Guard) error {
	if g.Equal != nil || g.Below != 0 {
		return fmt.Errorf("%w: a prefix guard on %s takes only absent", ErrGuard, g.Key)
	}
	held := heldUnder(snap, g.Key)
	if g.Absent && held {
		return fmt.Errorf("%w: a key under %s is present", ErrGuard, g.Key)
	}
	if !g.Absent && !held {
		return fmt.Errorf("%w: no key under %s", ErrGuard, g.Key)
	}
	return nil
}

func heldUnder(snap form.Snapshot, prefix string) bool {
	for path := range snap.All() {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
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
