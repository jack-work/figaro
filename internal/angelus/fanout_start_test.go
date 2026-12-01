package angelus

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
)

func withForkMaxChildren(t *testing.T, hs *Handlers, n string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[authz]\nfork_max_children = "+n+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	hs.h.configMu.Lock()
	hs.h.config = loaded
	hs.h.configMu.Unlock()
}

// [authz] fork_max_children starts a claimed fork at that many children
// instead of 0, never above what the forking figaro may hold itself.
func TestAClaimedForkStartsAtTheConfiguredMaxChildrenCappedByTheForkers(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	withForkMaxChildren(t, hs, "3")

	unlimited, _ := b.CreateConversation(outfit)
	out, err := callForkAsFigaro(t, hs, unlimited, rpc.ForkRequest{FigaroID: unlimited})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := maxChildrenOnBackend(t, b, out.Alternative); !ok || v != "3" {
		t.Fatalf("a fork by an unlimited figaro starts at max_children %s (present=%v), want the configured 3", v, ok)
	}

	capped, _ := b.CreateConversation(outfit)
	setMaxChildren(t, b, capped, 2)
	out, err = callForkAsFigaro(t, hs, capped, rpc.ForkRequest{FigaroID: capped})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := maxChildrenOnBackend(t, b, out.Alternative); !ok || v != "2" {
		t.Fatalf("a fork by a figaro capped at 2 starts at max_children %s (present=%v), want its own 2", v, ok)
	}

	owner, err := callFork(t, hs, rpc.ForkRequest{FigaroID: unlimited})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := maxChildrenOnBackend(t, b, owner.Alternative); ok {
		t.Fatalf("an unclaimed fork took max_children %s; it must start absent", v)
	}
}

func TestForkMaxChildrenBelowZeroIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[authz]\nfork_max_children = -1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(dir); err == nil {
		t.Fatal("a negative fork_max_children was accepted")
	}
}
