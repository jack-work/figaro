package daemon

import (
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/angelus"
)

// systemd SIGKILLs a stop that outlasts TimeoutStopSec, so a unit tighter
// than the drain's own bound cuts every drain short.
func TestTheUnitsLetTheDrainRunItsWholeBound(t *testing.T) {
	bound := angelus.StopBound(angelus.DrainBudget)
	re := regexp.MustCompile(`TimeoutStopSec = (\d+);`)
	for _, path := range []string{"../../nix/hm-module.nix", "../../nix/module.nix"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindSubmatch(raw)
		if m == nil {
			t.Fatalf("%s sets no TimeoutStopSec", path)
		}
		secs, _ := strconv.Atoi(string(m[1]))
		if got := time.Duration(secs) * time.Second; got <= bound {
			t.Errorf("%s: TimeoutStopSec %s does not outlast the stop bound %s", path, got, bound)
		}
	}
}
