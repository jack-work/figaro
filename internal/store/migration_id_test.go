package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func treePrint(t *testing.T, root string) map[string]string {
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

// Defends carry 8: between a newer build's swap and its commit marker the
// live directory is the uncommitted copy, and an older build that opened it
// would write into a store the newer build later swaps away.
func TestAStoreCarryingAMigrationIDIsRefusedUntouched(t *testing.T) {
	root := t.TempDir()
	be, err := NewXwalBackend(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.CreateOutfit("o", kv("brief", "b")); err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, MigrationIDName), []byte("3f9c0e5d2b7a41c8a6e2d0b9c4f1a7e3"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := treePrint(t, root)
	_, err = NewXwalBackend(root, 0)
	if !errors.Is(err, ErrMidMigration) || !strings.Contains(err.Error(), MigrationIDName) {
		t.Fatalf("open = %v, want a refusal naming %s", err, MigrationIDName)
	}
	if after := treePrint(t, root); !maps.Equal(before, after) {
		t.Fatalf("the refused open wrote the store:\nbefore %v\nafter  %v", before, after)
	}
}
