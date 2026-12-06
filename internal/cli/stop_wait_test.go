package cli

import (
	"testing"

	"github.com/jack-work/figaro/internal/angelus"
)

// figaro stop waits out the daemon's drain instead of reporting a failure
// while the daemon is still finishing its tool calls.
func TestStopWaitsOutTheDaemonsOwnStopBound(t *testing.T) {
	if bound := angelus.StopBound(angelus.DrainBudget); stopWait <= bound {
		t.Fatalf("stop waits %v; the daemon may take %v to stop", stopWait, bound)
	}
}
