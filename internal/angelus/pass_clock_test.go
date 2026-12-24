package angelus

import (
	"slices"
	"testing"
	"time"
)

func TestAPassThatLeavesADoubtRunsAgainSoonAndThenLessOften(t *testing.T) {
	var clock passClock
	var waits []time.Duration
	for _, inDoubt := range []bool{false, true, true, true, true, true, true, false, true} {
		waits = append(waits, clock.next(inDoubt))
	}
	m := time.Minute
	want := []time.Duration{60 * m, 5 * m, 10 * m, 20 * m, 40 * m, 60 * m, 60 * m, 60 * m, 5 * m}
	if !slices.Equal(waits, want) {
		t.Fatalf("waits %v, want %v", waits, want)
	}
}
