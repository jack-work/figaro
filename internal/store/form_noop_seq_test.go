package store

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func TestANoOpWriteKeepsItsSeqAcrossAReopen(t *testing.T) {
	if os.Getenv("STORE_OPEN_ISSUES") == "" {
		t.Skip("#301: a no-op or refused form write marks its seq answered in memory only")
	}
	root := t.TempDir()
	be, err := NewXwalBackend(root, 512)
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := be.CreateForm("", patchOf(t, map[string]string{"k": `1`}))
	if err != nil {
		t.Fatal(err)
	}
	same := form.Build(form.Snapshot{}, map[string]json.RawMessage{"k": json.RawMessage(`1`)}, nil)
	if _, err := be.ApplyFormWrite(id, FormWrite{Patch: same, Origin: Origin{Client: "c", Seq: 1}}); err != nil {
		t.Fatal(err)
	}
	before, err := be.FormLastSeq(id, "", "c")
	if err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	be, err = NewXwalBackend(root, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	after, err := be.FormLastSeq(id, "", "c")
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("last seq was %d before the reopen and %d after", before, after)
	}
}
