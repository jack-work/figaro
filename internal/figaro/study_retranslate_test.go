package figaro

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

func retranslateStudies(t *testing.T, be *store.XwalBackend, aria string) string {
	t.Helper()
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	d := provider.NewDeriver(BoundFormAccessorFor(be, aria), StudyAccessorsFor(be, aria))
	var out []string
	for _, e := range log.Read() {
		msg, snap, ok := d.Next(e)
		if !ok {
			continue
		}
		out = append(out, strings.Join(provider.StudyReminderTexts(msg, snap), "\n"))
		d.Commit(e, msg)
	}
	return strings.Join(out, "\n--\n")
}

func TestARetranslationAfterTheStudiedFormIsGoneReadsTheSameBytes(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	be.SetStudyFolder(func(id string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
		return formdelta.RecordDelivered(be, id, log, e)
	})
	src, _, err := be.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"brief":          json.RawMessage(`"watched"`),
		store.KeyHistory: json.RawMessage(`"studied"`),
	}, nil))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{"aria_id": json.RawMessage(`"a1"`)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 512)
	for i := 0; i < 120; i++ {
		if _, err := be.ApplyForm(src, form.Build(form.Snapshot{}, map[string]json.RawMessage{
			fmt.Sprintf("k%d", i%9): json.RawMessage(fmt.Sprintf(`"%d %s"`, i, pad)),
		}, nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent(fmt.Sprint(i))}}}); err != nil {
			t.Fatal(err)
		}
	}
	before := retranslateStudies(t, be, aria)
	if !strings.Contains(before, "study") {
		t.Fatal("the fixture rendered no study blocks")
	}
	if _, err := be.DropForm(aria, src); err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, nil)
	if err := be.SettleDroppedStudy(aria, src); err != nil {
		t.Fatal(err)
	}
	if err := hierarchytest.Of(be).Remove(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.RetainForms(context.Background(), false, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Studied(src); err == nil {
		t.Fatal("the studied form is still readable: the test proves nothing")
	}
	if after := retranslateStudies(t, be, aria); after != before {
		i := 0
		for i < len(before) && i < len(after) && before[i] == after[i] {
			i++
		}
		lo := max(0, i-200)
		t.Fatalf("a retranslation without the form changed bytes at %d of %d/%d:\nbefore %q\nafter  %q", i, len(before), len(after), before[lo:min(len(before), i+200)], after[lo:min(len(after), i+200)])
	}
}
