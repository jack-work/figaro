package store

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

func TestCuttingAParentsTranslationsKeepsWhatItsForkInherited(t *testing.T) {
	if os.Getenv("STORE_OPEN_ISSUES") == "" {
		t.Skip("open: a parent's channel cut erases the records its forks inherited")
	}
	be, err := NewXwalBackend(t.TempDir(), 512)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	outfit, err := be.CreateOutfit("fuzz", message.Patch{})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	ir, err := be.OpenFigIR(parent)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := ir.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: "user"}})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := be.OpenTranslator(parent, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: turn.LT, Payload: []json.RawMessage{json.RawMessage(`{"r":1}`)}}); err != nil {
		t.Fatal(err)
	}
	_, child, err := be.Fork(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.TruncateFrom(1); err != nil {
		t.Fatal(err)
	}
	ct, err := be.OpenTranslator(child, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(ct.Read()); got != 1 {
		t.Fatalf("the fork reads %d inherited translations after its parent's cut, want 1", got)
	}
}

func TestAForkOfAForkInheritsItsTranslations(t *testing.T) {
	if os.Getenv("STORE_OPEN_ISSUES") == "" {
		t.Skip("open: a tail fork of a fork with no turns of its own leaves the fork's translations out")
	}
	be, err := NewXwalBackend(t.TempDir(), 512)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	outfit, err := be.CreateOutfit("fuzz", message.Patch{})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := be.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	_, fork, err := be.Fork(conv)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := be.OpenTranslator(fork, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	ir, err := be.OpenFigIR(fork)
	if err != nil {
		t.Fatal(err)
	}
	tail := ir.Read()[len(ir.Read())-1].LT
	if _, err := tr.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: tail, Payload: []json.RawMessage{json.RawMessage(`{"r":1}`)}}); err != nil {
		t.Fatal(err)
	}
	_, grandchild, err := be.Fork(fork)
	if err != nil {
		t.Fatal(err)
	}
	gt, err := be.OpenTranslator(grandchild, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(gt.Read()); got != 1 {
		t.Fatalf("the grandchild reads %d translations, want the 1 its parent holds", got)
	}
}
