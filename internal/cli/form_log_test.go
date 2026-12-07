package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func TestFormLogSinceIsAVersionWhenItIsANumber(t *testing.T) {
	req, err := formLogRequest("@f", "queue.*.state,name", "64", "")
	if err != nil || req.After != 64 || req.Since != "" || !slices.Equal(req.Key, []string{"queue.*.state", "name"}) {
		t.Fatalf("%+v, %v", req, err)
	}
	req, err = formLogRequest("@f", "", "7d", "5")
	if err != nil || req.After != 0 || req.Since != "7d" || req.Limit != 5 || !req.Tail {
		t.Fatalf("%+v, %v", req, err)
	}
	if _, err := formLogRequest("@f", "", "", "0"); err == nil {
		t.Fatal("-n 0 accepted")
	}
}

func TestFormLogPrintsOneLinePerChangedLeaf(t *testing.T) {
	var p form.Patch
	if err := json.Unmarshal([]byte(`{"object":{"Update":{"queue":{"object":{"Update":{"x":{"object":{"Update":{"state":{"scalar":{"Before":"posted","After":"claimed"}}}}}}}}}}}`), &p); err != nil {
		t.Fatal(err)
	}
	lines := formLogLines(rpc.FormLogRecord{Version: 109, At: "2026-12-06T23:51:07.601Z", Patch: p, By: rpc.FormLogWriter{
		Principal: "user:1000", Aria: "80aae87c80851b8d996a00add2107b54", Roles: []rpc.FormLogRole{{ID: "@ee92", Name: "Figaro Engineer"}},
	}})
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "v109  ") || !strings.HasSuffix(lines[0], `80aae Figaro Engineer  queue.x.state  "posted" -> "claimed"`) {
		t.Fatalf("%q", lines)
	}
}
