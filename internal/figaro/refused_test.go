package figaro

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestARefusedPromptIsKeptForAWhile(t *testing.T) {
	s := NewSpool(t.TempDir())
	old := filepath.Join(s.dir, refusedDir, "long-ago")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-refusedFor - time.Hour)
	if err := os.Chtimes(old, then, then); err != nil {
		t.Fatal(err)
	}
	var last string
	for range refusedPerAria + 3 {
		var err error
		if last, err = s.KeepRefused("one", json.RawMessage(`{"text":"three\nlines\nlong"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := os.ReadFile(last); err != nil || string(raw) != `{"text":"three\nlines\nlong"}` {
		t.Fatalf("the newest reads %q, %v", raw, err)
	}
	if kept, _ := os.ReadDir(filepath.Dir(last)); len(kept) != refusedPerAria {
		t.Fatalf("%d are kept, want %d", len(kept), refusedPerAria)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("one kept past its time is still there: %v", err)
	}
	if ids, err := s.Arias(); err != nil || len(ids) != 0 {
		t.Fatalf("the spool takes a refused prompt for one to deliver: %v, %v", ids, err)
	}
}
