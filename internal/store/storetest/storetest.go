// Package storetest builds on-disk store shapes for tests outside the store.
package storetest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

func Set(k, v string) message.Patch {
	raw, _ := json.Marshal(v)
	return form.Build(form.Snapshot{}, map[string]json.RawMessage{k: raw}, nil)
}

func Open(t testing.TB, root string) *store.XwalBackend {
	t.Helper()
	b, err := store.NewXwalBackend(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func Close(t testing.TB, b *store.XwalBackend) {
	t.Helper()
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

// Conversation writes one conversation with IR and form history and returns
// its id; the store is closed after.
func Conversation(t testing.TB, root string, turns int) string {
	t.Helper()
	b := Open(t, root)
	defer Close(t, b)
	return conversation(t, b, turns)
}

func conversation(t testing.TB, b *store.XwalBackend, turns int) string {
	t.Helper()
	outfit, err := b.CreateOutfit("o", Set("system.model", "m"))
	if err != nil {
		t.Fatal(err)
	}
	conv, err := b.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	ir, err := b.OpenFigIR(conv)
	if err != nil {
		t.Fatal(err)
	}
	for i := range turns {
		if _, err := ir.Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role:    message.RoleInput,
			Content: []message.Content{message.TextContent(strings.Repeat("x", 64+i))},
		}}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.ApplyForm(conv, Set("mantra", strings.Repeat("m", i+1))); err != nil {
			t.Fatal(err)
		}
	}
	return conv
}

// StampedOwnLog leaves the shape every open refuses with ErrAbsorbConflict:
// a fork whose form channel owns a log from 1 under a .fork that names the
// inherited base. It returns the fork's id.
func StampedOwnLog(t testing.TB, root string) string {
	t.Helper()
	b := Open(t, root)
	conv := conversation(t, b, 5)
	_, alt, err := b.ForkAt(conv, 3)
	if err != nil {
		t.Fatal(err)
	}
	Close(t, b)
	formDir := filepath.Join(root, "form", nodeDir(t, root, alt))
	marker := filepath.Join(formDir, ".fork")
	inherited, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("base=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b = Open(t, root)
	for i := range 3 {
		if _, err := b.ApplyForm(alt, Set("brief", strings.Repeat("b", i+1))); err != nil {
			t.Fatal(err)
		}
	}
	Close(t, b)
	if err := os.WriteFile(marker, inherited, 0o644); err != nil {
		t.Fatal(err)
	}
	return alt
}

func nodeDir(t testing.TB, root, aria string) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "ir"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(root, "ir", e.Name(), ".node"))
		if err != nil {
			continue
		}
		if strings.Contains(string(raw), "\ntrunk="+aria+"\n") {
			return e.Name()
		}
	}
	t.Fatalf("no node directory carries %s", aria)
	return ""
}

// Generation rewrites the sidecar's store-version, as an older build left it.
func Generation(t testing.TB, root string, gen int) {
	t.Helper()
	path := filepath.Join(root, "schema.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f["store-version"] = gen
	delete(f, "downgrade")
	out, _ := json.MarshalIndent(f, "", "  ")
	if err := os.WriteFile(path, append(out, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// DropSidecarFields removes fields as an older build's fixed-struct rewrite
// of the sidecar does.
func DropSidecarFields(t testing.TB, root string, fields ...string) {
	t.Helper()
	path := filepath.Join(root, "schema.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	for _, k := range fields {
		delete(f, k)
	}
	out, _ := json.MarshalIndent(f, "", "  ")
	if err := os.WriteFile(path, append(out, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Print maps every path under root to its type, mode and content hash.
func Print(t testing.TB, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel] = "dir " + info.Mode().String()
			return nil
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			dest, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out[rel] = "link " + dest
			return nil
		}
		if !info.Mode().IsRegular() {
			out[rel] = info.Mode().String()
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[rel] = info.Mode().String() + " " + hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
