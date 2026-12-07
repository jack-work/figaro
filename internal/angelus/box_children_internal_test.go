package angelus

import (
	"context"
	"os"
	"path/filepath"
	"testing"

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
