package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/stretchr/testify/require"
)

func birthPatch(v string) form.Patch {
	raw, _ := json.Marshal(v)
	return form.Build(form.Snapshot{}, map[string]json.RawMessage{"birth.mark": raw}, nil)
}

func within(t *testing.T, what string, d time.Duration, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		require.NoError(t, err, what)
	case <-time.After(d):
		t.Fatalf("%s waited on a birth in progress", what)
	}
}

// A birth takes no store lock: a removal or a stump change holding it
// exclusively does not hold back a fork, and the xwal birth protocol (births
// in flight, validated publish) is what coordinates them.
func TestABirthTakesNoStoreLock(t *testing.T) {
	be, _ := realAria(t, 2, 16)
	parent := mustNewAriaTB(t, be)
	be.store.mu.Lock()
	defer be.store.mu.Unlock()
	within(t, "a fork", 5*time.Second, func() error {
		_, _, _, err := be.store.ForkWith(parent, 0, birthPatch("beside"))
		return err
	})
	within(t, "a birth under the root", 5*time.Second, func() error {
		_, _, _, err := be.store.ForkWith("", 0, birthPatch("root"))
		return err
	})
}

// Reads of the tree share the store lock with each other and with opens.
func TestReadsOfTheTreeShareTheStoreLock(t *testing.T) {
	be, id := realAria(t, 2, 16)
	be.store.mu.RLock()
	defer be.store.mu.RUnlock()
	for what, read := range map[string]func(){
		"LastTS":       func() { be.store.LastTS(id) },
		"LineageLinks": func() { be.store.LineageLinks(id) },
		"OwnerOf":      func() { _, _ = be.store.OwnerOf(id, 1) },
	} {
		within(t, what, 5*time.Second, func() error { read(); return nil })
	}
}

// A birth's fsync can stall for seconds on a loaded disk. It runs after the
// store lock is released, so a listing that must rebuild the topology does
// not wait behind it.
func TestABirthsStalledSyncHoldsNoStoreLock(t *testing.T) {
	be, id := realAria(t, 4, 32)
	const child = "c0ffee00c0ffee00c0ffee00c0ffee00"
	drawn := drawTrunkID
	drawTrunkID = func() string { return child }
	t.Cleanup(func() { drawTrunkID = drawn })

	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	be.store.syncs.get(syncKey{aria: child, channel: chanIR}, func(uint64) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
		return nil
	})
	t.Cleanup(func() { close(gate) })

	born := make(chan error, 1)
	go func() {
		_, _, _, err := be.store.ForkWith(id, 0, birthPatch("stalled"))
		born <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the birth never reached its sync")
	}
	within(t, "a listing", 100*time.Millisecond, func() error {
		be.store.Nodes()
		return nil
	})
	require.NoError(t, <-born)
}

// A child is in the index from its publish until its birth records land. A
// listing in that window sees it whole, as the index has it, and the view
// it caches matches the one taken after the birth.
func TestAListingBetweenABirthsPublishAndItsRecordsSeesTheChildWhole(t *testing.T) {
	be, _ := realAria(t, 2, 16)
	parent := mustNewAriaTB(t, be)
	var during NodeView
	var seen bool
	be.store.testBorn = func(child string) {
		during, seen = be.store.topologySnapshot().byID[child]
		be.store.LastTS(child)
		be.store.LineageLinks(child)
	}
	child, _, _, err := be.store.ForkWith(parent, 0, birthPatch("window"))
	be.store.testBorn = nil
	require.NoError(t, err)
	require.True(t, seen, "a listing between publish and the birth records did not see the child")
	after, ok := be.store.topologySnapshot().byID[child]
	require.True(t, ok)
	require.Equal(t, parent, after.Parent)
	require.Equal(t, after, during, "the view cached in the window differs from the one after the birth")
	require.NotZero(t, be.store.LastTS(child), "the child's birth record is not read after the birth")
}
