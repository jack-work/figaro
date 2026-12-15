//go:build linux

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Defends a box reporting to a seat through the real CLI and the box endpoint: a
// box holding send:role:@R and no read on R reaches R's holder with send -f
// and with a blocking send by flag or by position, and learns nothing of it,
// not even who holds it; an aria outside its grants stays unseen.
func TestABoxReportsToASeatItMayNotRead(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a daemon; skipped under -short")
	}
	prov := newScriptedProvider(t, func(string) (bool, string) { return false, sseText("noted") })
	r := newRestartRig(t)
	r.env = append(r.env, "ANTHROPIC_BASE_URL="+prov.srv.URL, "FIGARO_NO_BIND=1")
	holder := r.newEmptyAria()
	stranger := r.newEmptyAria()
	desk := r.roleFor(holder, "desk")
	r.run("stop", "--force")

	endpoint := filepath.Join(r.root, "box.sock")
	policy := fmt.Sprintf(`
[roles.owner]
permissions = ["*:*"]

[[bind]]
role = "owner"
principals = ["user:%d"]

[roles.sandbox-box]
permissions = ["send:role:%s"]

[[bind]]
role = "sandbox-box"
principals = ["sandbox:b@local:box"]
`, os.Getuid(), desk)
	if err := os.WriteFile(filepath.Join(r.root, "config", "policy.toml"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(r.root, "config", "config.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(f, "[authz]\npolicy = \"policy.toml\"\n[sandbox.boxes.b]\nexec = %q\nendpoint = %q\noutfits = [\"default\"]\nproviders = [\"anthropic\"]\n", filepath.Join(r.root, "box-exec.sock"), endpoint)
	f.Close()
	r.run("list")

	box := func(args ...string) (string, error) {
		c := r.cmd(args...)
		c.Env = append(c.Env, "FIGARO_TROUPE=unix://"+endpoint)
		out, err := c.CombinedOutput()
		return string(out), err
	}

	n := prov.count()
	out, err := box("send", "-f", "--id", desk, "--", "box to its seat")
	if err != nil {
		t.Fatalf("a box holding send:role:%s could not send -f to it: %v\n%s", desk, err, out)
	}
	if !strings.Contains(out, "sent to") {
		t.Fatalf("send -f told a send-only box to follow: %q", out)
	}
	prov.awaitAsk(t, n, 30*time.Second, "box to its seat")
	if strings.Contains(out, holder) || strings.Contains(out, ariaName(holder)) {
		t.Fatalf("send -f told a send-only box who holds the seat: %q", out)
	}

	n = prov.count()
	out, err = box("send", "--id", desk, "--", "box waits on its seat")
	if err != nil {
		t.Fatalf("a blocking send to the seat failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "but not listen") || strings.Contains(out, "noted") {
		t.Fatalf("a blocking send showed a send-only box the holder's turn: %q", out)
	}
	prov.awaitAsk(t, n, 30*time.Second, "box waits on its seat")
	if strings.Contains(out, holder) || strings.Contains(out, ariaName(holder)) {
		t.Fatalf("a blocking send told a send-only box who holds the seat: %q", out)
	}

	n = prov.count()
	out, err = box("send", desk, "--", "box names its seat positionally")
	if err != nil {
		t.Fatalf("a positional send to the seat failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "but not listen") || strings.Contains(out, "noted") || strings.Contains(out, holder) || strings.Contains(out, ariaName(holder)) {
		t.Fatalf("a positional send showed a send-only box the holder or its turn: %q", out)
	}
	prov.awaitAsk(t, n, 30*time.Second, "box names its seat positionally")

	if out, err := box("send", desk+":1", "--", "box forks its seat"); err == nil {
		t.Fatalf("a send-only box forked the seat at a turn:\n%s", out)
	} else if strings.Contains(out, holder) || strings.Contains(out, ariaName(holder)) {
		t.Fatalf("a refused fork-send named the seat's holder: %q", out)
	}

	for _, args := range [][]string{
		{"send", "-f", "--id", stranger, "--", "box to a stranger"},
		{"state", "show", "--id", holder, "-j"},
		{"state", "show", "--id", desk, "-j"},
	} {
		if out, err := box(args...); err == nil {
			t.Fatalf("figaro %s answered a box that may only send to %s:\n%s", strings.Join(args, " "), desk, out)
		}
	}
}
