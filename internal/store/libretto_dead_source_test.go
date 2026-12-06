package store

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// A source unlinked while nothing followed it never sends the tombstone, so
// the libretto has to notice on its next open: say alive=false once, and stop
// trying to attach (each try opened the dead source and logged a line).
func TestALibrettoWhoseSourceWasDeletedWhileUnfollowedSaysDeadOnce(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Libretto(src); err != nil {
		t.Fatal(err)
	}
	be.Close()

	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err := again.Remove(src, false); err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	lib, err := again.Libretto(src)
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := lib.State().Get("system.libretto.alive")
	var alive bool
	if !ok || json.Unmarshal(raw, &alive) != nil || alive {
		t.Fatalf("the copy of a deleted source says alive=%s", raw)
	}
	if _, ok := lib.State().Get("brief"); !ok {
		t.Fatal("marking the copy dead lost its state")
	}
	written := lib.Version()
	for range 3 {
		if _, err := again.Libretto(src); err != nil {
			t.Fatal(err)
		}
	}
	if lib.Version() != written {
		t.Fatalf("the death was written again: version %d, then %d", written, lib.Version())
	}
	if strings.Contains(logged.String(), "not following its source") {
		t.Fatalf("each call still retries the dead source:\n%s", logged.String())
	}
}
