package angelus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/figaro/wire"
	"github.com/jack-work/figaro/internal/provider"
)

type leaseSpy struct {
	lease string
	sent  chan string
}

func (*leaseSpy) Name() string        { return "mock" }
func (*leaseSpy) Fingerprint() string { return "leasespy/v1" }
func (*leaseSpy) SetModel(string)     {}
func (*leaseSpy) Models(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (s *leaseSpy) Lease() string { return s.lease }

func (s *leaseSpy) Send(_ context.Context, _ provider.SendInput, bus provider.Bus) error {
	msg := message.Message{Role: message.RoleOutput, Content: []message.Content{message.TextContent("done")}, StopReason: message.StopEnd}
	bus.PushMessageEnd(string(msg.StopReason))
	bus.PushFigaro(msg)
	s.sent <- s.lease
	return nil
}

func TestACreateBornAriaInALeasedBoxSpendsUnderTheLeaseFromItsFirstTurn(t *testing.T) {
	sent := make(chan string, 4)
	r := newRigProviding(t, leasingPolicy, leasingConfig, func(_ string, knobs provider.Knobs) (provider.Provider, error) {
		return &leaseSpy{lease: knobs.Lease, sent: sent}, nil
	}, thatWakesFigaros)
	if err := wire.Install(r.backend.Store(), t.TempDir(), wire.Capabilities{Trunks: true}); err != nil {
		t.Fatal(err)
	}
	r.writeLeasedOutfit(t, leasedOutfit)
	workers, err := angelus.OpenWorkerPools(t.TempDir(), r.a.Settings)
	if err != nil {
		t.Fatal(err)
	}
	r.a.Workers = workers
	r.a.Policies.SetLeases(workers)
	r.a.Policies.SetPoolDaemon(true)
	installRou2(r)

	leased, err := r.lease(asBroker(), `{"pool":"groups","key":"chat:1"}`)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := workers.Ledger.Find("groups", "chat:1", leased.Generation)
	if !ok || row.Rou2Lease == "" {
		t.Fatalf("canary: the lease has no rou2 lease: %+v", row.WithoutBearer())
	}
	body := fmt.Sprintf("[system]\nprovider = \"mock\"\nmodel = \"m\"\nsandbox = %q\n", leased.Box)
	if err := os.WriteFile(filepath.Join(filepath.Dir(r.policy), "outfits", "inlease.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h[rpc.MethodConfigure](asOwner(), json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	born, err := r.create(asOwner(), "inlease")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.sandboxOf(t, born.FigaroID); got != leased.Box {
		t.Fatalf("canary: the create landed in %q, want %q", got, leased.Box)
	}
	if _, err := r.h[rpc.MethodQua](asOwner(), withAria(t, born.FigaroID, rpc.QuaRequest{Text: "go"})); err != nil {
		t.Fatal(err)
	}
	select {
	case lease := <-sent:
		if lease != row.Rou2Lease {
			t.Fatalf("the first turn spent under lease %q, want %q", lease, row.Rou2Lease)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first turn never reached the provider")
	}
}
