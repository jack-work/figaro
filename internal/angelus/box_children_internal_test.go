package angelus

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/store"
)

func TestTheChildrensBoxOfABegetterThatCannotBeReadIsAnError(t *testing.T) {
	dir := t.TempDir()
	body := "[sandbox.boxes.host]\nexec = \"/run/host.sock\"\nchildren = \"sandbox\"\n[sandbox.boxes.sandbox]\nexec = \"/run/sandbox.sock\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	h := &handlers{angelus: &Angelus{Backend: backend}, config: loaded}
	if box, err := h.childrenBoxOf(context.Background(), "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatalf("an unreadable begetter gave box %q and no error: a birth would go ahead without knowing its box", box)
	}
}

func TestWithNoBoxDeclaringChildrenAnUnreadableBegetterChangesNothing(t *testing.T) {
	dir := t.TempDir()
	body := "[sandbox.boxes.host]\nexec = \"/run/host.sock\"\n[sandbox.boxes.sandbox]\nexec = \"/run/sandbox.sock\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	h := &handlers{angelus: &Angelus{Backend: backend}, config: loaded}
	ctx := authz.WithToolOf(context.Background(), "fedcba9876543210fedcba9876543210")
	for _, begetters := range [][]string{nil, {"0123456789abcdef0123456789abcdef"}} {
		if box, err := h.childrenBoxOf(ctx, begetters...); box != "" || err != nil {
			t.Fatalf("begetters %v: box %q, err %v; with no children key the birth goes as on v0.103.0", begetters, box, err)
		}
	}
}
