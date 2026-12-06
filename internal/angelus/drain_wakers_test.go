package angelus_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
)

func spoolOf(t *testing.T, dir, aria string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, aria+".json"))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// carry 2: a failed turn's notice for a dormant figaro, while the daemon
// drains, waits in that figaro's spool instead of being dropped with
// "the daemon is stopping".
func TestAFailureNoticeDuringTheDrainWaitsInTheSpool(t *testing.T) {
	r, failing, target := noticeRig(t)
	dir := t.TempDir()
	r.a.Spool = figaro.NewSpool(dir)
	r.a.Registry.SetDraining()

	failAs(t, r, failing, target, rpc.Principal{Kind: rpc.PrincipalUser, ID: strconv.Itoa(os.Getuid())})
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(spoolOf(t, dir, target), "failed (rate_limited)") {
		if time.Now().After(deadline) {
			t.Fatalf("the notice never reached the dormant figaro's spool: %q", spoolOf(t, dir, target))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r.a.Registry.Get(target) != nil {
		t.Fatal("the drain woke the dormant figaro")
	}
}

// carry 2: a worker's delivery to a dormant seat during the drain is taken,
// waits in the seat's spool, and a retry of the same id is recognised from
// the spool once the daemon has forgotten what it queued.
func TestADeliveryDuringTheDrainWaitsInTheSeatsSpool(t *testing.T) {
	r := leasingRig(t)
	dir := t.TempDir()
	r.a.Spool = figaro.NewSpool(dir)
	lease, err := r.lease(asBroker(), `{"pool":"groups","key":"chat:10"}`)
	if err != nil {
		t.Fatal(err)
	}
	if r.a.Registry.Get(lease.Aria) != nil {
		if err := r.a.Registry.Kill(lease.Aria); err != nil {
			t.Fatal(err)
		}
	}
	r.a.Registry.SetDraining()

	const delivery = `{"pool":"groups","key":"chat:10","generation":1,"id":"msg:-100:9","text":"while it drains"}`
	for i := 0; i < 2; i++ {
		got, err := r.deliver(asBroker(), delivery)
		if err != nil || !got.Queued {
			t.Fatalf("delivery %d during the drain answered %+v (%v)", i+1, got, err)
		}
		r.a.Workers.ForgetLease(lease.Box)
	}
	held := spoolOf(t, dir, lease.Aria)
	if strings.Count(held, "msg:-100:9") != 1 || !strings.Contains(held, "while it drains") {
		t.Fatalf("the seat's spool holds %q, want the delivery once with its id", held)
	}
	if r.a.Registry.Get(lease.Aria) != nil {
		t.Fatal("the drain woke the seat")
	}
}
