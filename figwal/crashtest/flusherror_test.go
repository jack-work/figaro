package crashtest

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func chmodTree(t *testing.T, root string, mode os.FileMode) {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i], mode); err != nil {
			t.Fatal(err)
		}
	}
}

func TestASyncThatFailsKeepsItsRecordsForTheNextSync(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s")
	st, trunk, err := createStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	salt := "flusherr"
	appended := 0
	appendN := func(n int) {
		for i := 0; i < n; i++ {
			q := uint64(appended + 1)
			if _, err := st.AppendMain(trunk, encodePayload(trunk, chanMain, q, q+1, salt)); err != nil {
				t.Fatalf("append %d: %v", appended+1, err)
			}
			appended++
		}
	}
	appendN(60)
	if err := st.Sync(); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{chanMain, chanNotes, chanState} {
		chDir := filepath.Join(dir, ch)
		if _, err := os.Stat(chDir); err == nil {
			chmodTree(t, chDir, 0o555)
		}
	}
	restore := func() {
		for _, ch := range []string{chanMain, chanNotes, chanState} {
			chDir := filepath.Join(dir, ch)
			if _, err := os.Stat(chDir); err == nil {
				chmodTree(t, chDir, 0o755)
			}
		}
	}
	defer restore()

	appendN(60)
	if err := st.Sync(); err == nil {
		t.Fatal("a sync into read-only segment directories reported success")
	}
	restore()
	if err := st.Sync(); err != nil {
		t.Fatalf("the sync after the directories are writable again: %v", err)
	}
	appendN(4)
	if err := st.Close(); err != nil {
		t.Fatalf("close after recovery: %v", err)
	}

	st2, err := openStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	recs, err := st2.ReadAll(trunk, chanMain)
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, r := range recs {
		if p, ours, valid := decodePayload(r.Payload, salt); ours {
			if !valid {
				t.Fatalf("chanLT %d: bad checksum", r.ChanLT)
			}
			got++
			if p.Q != uint64(got) {
				t.Fatalf("q sequence broken at chanLT %d: got %d want %d", r.ChanLT, p.Q, got)
			}
		}
	}
	if got != appended {
		t.Fatalf("appended %d records, %d survived a failed sync and a clean close", appended, got)
	}
}
