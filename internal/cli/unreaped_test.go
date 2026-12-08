package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func TestStatusWarnsOfSessionsLeftInABox(t *testing.T) {
	marker, _ := json.Marshal("sessions of scope dac6cb6d may still run in box judge, which it left at 2026-12-08T03:00:00Z")
	snap := form.Snapshot{}.Apply(form.Build(form.Snapshot{}, map[string]json.RawMessage{form.SandboxUnreapedOf("judge"): marker}, nil))
	var out bytes.Buffer
	printStatusPanel(&out, &rpc.FigaroInfoResponse{ID: "dac6cb6d", State: "idle"}, false, 0, snap)
	if !strings.Contains(out.String(), "warning:") || !strings.Contains(out.String(), "box judge") {
		t.Fatalf("status does not warn of the sessions left in judge:\n%s", out.String())
	}
	out.Reset()
	printStatusPanel(&out, &rpc.FigaroInfoResponse{ID: "dac6cb6d", State: "idle"}, false, 0, form.Snapshot{})
	if strings.Contains(out.String(), "warning:") {
		t.Fatalf("status warns with nothing left:\n%s", out.String())
	}
}

func TestLsMarksAnAriaThatLeftSessionsInABox(t *testing.T) {
	figs := []rpc.FigaroInfoResponse{
		{ID: ovA, Vector: []int{1}, Mantra: "alpha one", Unreaped: []string{"judge"}},
		{ID: ovB, Vector: []int{2}, Mantra: "bravo two"},
	}
	tree, _ := listTree(figs, "", -1)
	var alpha, bravo string
	for _, line := range strings.Split(renderListRows(tree.Rows(), 160, false), "\n") {
		switch plain := stripANSI(line); {
		case strings.Contains(plain, "alpha one"):
			alpha = plain
		case strings.Contains(plain, "bravo two"):
			bravo = plain
		}
	}
	if !strings.Contains(alpha, "sessions left in judge") {
		t.Errorf("alpha's row %q does not mark the sessions left in judge", alpha)
	}
	if strings.Contains(bravo, "sessions left") {
		t.Errorf("bravo's row %q is marked with nothing left", bravo)
	}
}
