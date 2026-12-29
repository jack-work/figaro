package angelus

import (
	"context"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

func TestTheListingSaysWhenAFormWasReaped(t *testing.T) {
	hs, b, _ := fanoutHandlers(t)
	id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, rawKeys(t, map[string]any{"name": "note"}), nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, rawKeys(t, map[string]any{store.ReapedKey: id}), nil)); err != nil {
		t.Fatal(err)
	}
	out, err := hs.h.listing(inProcess(context.Background()), rpc.ListRequest{Global: true}, listScope{unchecked: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range out.Figaros {
		if row.ID == id {
			if row.ReapedAt == 0 {
				t.Fatal("a reaped form is listed as alive")
			}
			return
		}
	}
	t.Fatal("the form is in no row")
}
