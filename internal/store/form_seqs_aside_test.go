package store

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

// The watermark keeps client seqs under system; a scalar there left them no
// room, so a retry after a reopen was applied a second time.
func TestAClientRetryIsStillADuplicateAfterAWatermark(t *testing.T) {
	root := t.TempDir()
	be, err := NewXwalBackend(root, 512)
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := be.CreateForm("", patchOf(t, map[string]string{"k": `1`}))
	if err != nil {
		t.Fatal(err)
	}
	set := func(k, v string) form.Patch {
		return form.Build(form.Snapshot{}, map[string]json.RawMessage{k: json.RawMessage(v)}, nil)
	}
	if _, err := be.ApplyFormWrite(id, FormWrite{Patch: set("system", `"plain"`), Origin: Origin{Client: "c", Seq: 1}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if _, err := be.ApplyForm(id, set("pad", fmt.Sprintf(`"%040d"`, i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	be, err = NewXwalBackend(root, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	v, err := be.ApplyFormWrite(id, FormWrite{Patch: set("k", `3`), Origin: Origin{Client: "c", Seq: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Duplicate {
		t.Fatal("the retry of seq 1 was applied again after the reopen")
	}
}
