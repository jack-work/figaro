package cli

import "testing"

func TestAKeyUnboundInThePitLayerDoesNotReachTheCommentHandler(t *testing.T) {
	tr, v, _ := queuesFormPit(t, queueEntries()...)
	if diags := withUserKeys(t, binds("pit", "x", "")); len(diags) > 0 {
		t.Fatal(diags)
	}
	var sent []string
	tr.command = func(line string) { sent = append(sent, line) }
	focusRow(t, tr, v, "queues")
	tr.key('x')
	if !tr.pit.open() {
		t.Fatal("x, unbound in the pit layer, closed the pit")
	}
	if len(sent) != 0 {
		t.Fatalf("x ran %v; the comment handler is not the pit's", sent)
	}
	tr.status.mu.Lock()
	defer tr.status.mu.Unlock()
	for _, n := range tr.status.notices {
		t.Fatalf("x left the note %q: the transcript layer's delete answered inside a pit", n.text)
	}
}
