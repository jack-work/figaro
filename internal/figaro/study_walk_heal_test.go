package figaro_test

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

// A record whose row was not written yet, by a crash or an error, is told all
// the same: the deriver has the row written and reads it, while it walks.
func TestARecordWithoutItsRowIsHealedWhereItIsTold(t *testing.T) {
	b, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	patch := func(kv map[string]string) message.Patch {
		set := map[string]json.RawMessage{}
		for k, v := range kv {
			set[k] = json.RawMessage(v)
		}
		return form.Build(form.Snapshot{}, set, nil)
	}
	outfit, err := b.CreateOutfit("o", patch(map[string]string{"credo": `"figaro"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, err := b.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := b.CreateForm("", patch(map[string]string{"goal": `"a"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.StudyForm(aria, src, nil); err != nil {
		t.Fatal(err)
	}
	b.SetObservedForms(aria, []string{src})
	log, err := b.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	record := func(value string, delivered bool) arialog.Entry[message.Message] {
		t.Helper()
		if _, err := b.ApplyForm(src, patch(map[string]string{"goal": value})); err != nil {
			t.Fatal(err)
		}
		e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput}})
		if err != nil {
			t.Fatal(err)
		}
		if delivered {
			if err := formdelta.RecordDelivered(b, aria, log, e); err != nil {
				t.Fatal(err)
			}
		}
		return e
	}
	d := provider.NewDeriver(figaro.BoundFormAccessorFor(b, aria), nil)
	for i, delivered := range []bool{true, false, false, true, false} {
		e := record(`"`+string(rune('b'+i))+`"`, delivered)
		msg, _, ok := d.Next(e)
		if !ok || len(msg.StudyPatches[src]) != 1 {
			t.Fatalf("record %d, its row written before %v: %d patches told", e.LT, delivered, len(msg.StudyPatches[src]))
		}
		d.Commit(e, msg)
	}
	rows, err := b.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(rows.Read()); n != 5 {
		t.Errorf("%d rows stand behind five records", n)
	}
}
