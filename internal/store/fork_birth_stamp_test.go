package store

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/stretchr/testify/require"
)

func TestAForkOfABusyParentIsAlwaysStampedWithIt(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	require.NoError(t, err)
	stamp := func(from string) form.Patch {
		return form.Build(form.Snapshot{}, map[string]json.RawMessage{
			form.ForkedFromKey: json.RawMessage(`"` + from + `"`),
			"system.ttl":       json.RawMessage(`"8h"`),
		}, nil)
	}
	grand := mustNewAriaTB(t, be)
	parent, _, err := be.ForkWith(grand, 0, stamp(grand))
	require.NoError(t, err)

	stop := make(chan struct{})
	var writers sync.WaitGroup
	for w := 0; w < 3; w++ {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				case <-time.After(200 * time.Microsecond):
				}
				p := form.Build(form.Snapshot{}, map[string]json.RawMessage{fmt.Sprintf("busy.%d", w): json.RawMessage(fmt.Sprint(i))}, nil)
				if _, err := be.ApplyFormPrivileged(parent, p); err != nil {
					t.Errorf("busy parent: %v", err)
					return
				}
			}
		}()
	}
	var kids []string
	for i := 0; i < 150; i++ {
		kid, _, err := be.ForkWith(parent, 0, stamp(parent))
		require.NoError(t, err)
		kids = append(kids, kid)
	}
	close(stop)
	writers.Wait()

	stamped := func(be *XwalBackend, when string) {
		for i, kid := range kids {
			snap, err := be.FormState(kid)
			require.NoError(t, err)
			raw, _ := form.RuntimeGet(snap, form.ForkedFromKey)
			require.Equal(t, `"`+parent+`"`, string(raw), "%s: fork %d", when, i)
			require.True(t, snap.Has("system.ttl"), "%s: fork %d keeps its lifetime", when, i)
		}
	}
	stamped(be, "live")
	be.Close()
	again, err := NewXwalBackend(dir, 0)
	require.NoError(t, err)
	defer again.Close()
	stamped(again, "read again")
}
