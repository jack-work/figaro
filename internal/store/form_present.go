package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"

	"github.com/jack-work/figaro/api/form"
)

var (
	ErrGuard       = errors.New("form: a guard refused the write")
	ErrPresentOnly = errors.New("form: this form keeps only present state; a patched write does not apply")
)

type Guard struct {
	Key     string
	Present bool
	Equal   json.RawMessage
	Below   uint64
	Absent  bool
}

func NewPresentForm() *Form {
	f := NewMemForm()
	f.presentOnly = true
	return f
}

func (f *Form) Present() (form.Snapshot, uint64) {
	st := f.state.Load()
	return st.present, st.presentVersion
}

func guardsHold(st *formState, guards []Guard) error {
	for _, g := range guards {
		snap := st.snap
		if g.Present {
			snap = st.present
		}
		raw, ok := snap.Get(g.Key)
		if g.Absent && ok {
			return fmt.Errorf("%w: %s is present", ErrGuard, g.Key)
		}
		if g.Equal != nil && (!ok || !sameJSON(raw, g.Equal)) {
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

func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
