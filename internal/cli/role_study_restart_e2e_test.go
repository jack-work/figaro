package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func TestAStudyLeftPendingIsAppliedByTheNextDaemon(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a daemon and restarts it; skipped under -short")
	}
	prov := newScriptedProvider(t, func(string) (bool, string) { return false, sseText("ack") })
	rig := newSendRig(t, prov.srv.URL)
	holder := rig.mint(t, "first")
	prov.awaitAsk(t, 0, 30*time.Second, "first")
	rig.must(t, "stop")

	var state string
	for _, kv := range rig.env {
		if v, ok := strings.CutPrefix(kv, "FIGARO_STATE_DIR="); ok {
			state = v
		}
	}
	b, err := store.NewXwalBackend(filepath.Join(state, "arias"), 0)
	if err != nil {
		t.Fatal(err)
	}
	newForm := func(set map[string]json.RawMessage) string {
		id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, set, nil))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	source := newForm(map[string]json.RawMessage{"queue.a": json.RawMessage(`"x"`)})
	role := newForm(map[string]json.RawMessage{
		"name":                       json.RawMessage(`"seat"`),
		form.RoleStudiesPath(source): json.RawMessage(`null`),
	})
	if err := b.MarkRoleStudyPending(holder, role, source); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	rig.start(t)

	deadline := time.Now().Add(30 * time.Second)
	for {
		out, err := rig.cmd("state", "show", "--id", holder, "-j").Output()
		if err != nil {
			t.Fatalf("state show: %v\n%s", err, out)
		}
		var shown struct {
			Runtime struct {
				Studies map[string]json.RawMessage `json:"studies"`
				Pending map[string]json.RawMessage `json:"role_studies_pending"`
			} `json:"runtime"`
		}
		if err := json.Unmarshal(out, &shown); err != nil {
			t.Fatalf("state show -j: %v\n%s", err, out)
		}
		if _, ok := shown.Runtime.Studies[source]; ok && len(shown.Runtime.Pending) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the study left pending was not applied: %s", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
