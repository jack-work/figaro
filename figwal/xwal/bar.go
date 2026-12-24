package xwal

import (
	"errors"
	"fmt"
)

var ErrBeingDeleted = errors.New("is being deleted")

func (t *Trunks) BarBirths(trunks []TrunkID) (release func()) {
	state := rootTopologyStateFor(t.registryRoot)
	shift := func(by int) {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.barred == nil {
			state.barred = map[string]int{}
		}
		for _, id := range trunks {
			if state.barred[id] += by; state.barred[id] == 0 {
				delete(state.barred, id)
			}
		}
	}
	shift(1)
	t.awaitPublishesInFlight()
	return func() { shift(-1) }
}

func (t *Trunks) BarUntilUnlinked(trunks []TrunkID) {
	state := rootTopologyStateFor(t.registryRoot)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.barredForGood == nil {
		state.barredForGood = map[string]struct{}{}
	}
	for _, id := range trunks {
		state.barredForGood[id] = struct{}{}
	}
}

func (t *Trunks) refuseBarred(trunk TrunkID) error {
	state := rootTopologyStateFor(t.registryRoot)
	state.mu.Lock()
	defer state.mu.Unlock()
	if _, dying := state.barredForGood[trunk]; dying || state.barred[trunk] > 0 {
		return fmt.Errorf("%s %w", trunk, ErrBeingDeleted)
	}
	return nil
}
