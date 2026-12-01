package cli

import (
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

func TestAPitOnlyActionTypedOnTheColonLineRunsAgainstTheOpenPitAndLeavesItOpen(t *testing.T) {
	in := &interactiveInput{mu: new(renderLock)}
	in.lt = newLivelogTurn(newFrameTape(100, 30), 100, 30, &renderSettings{}, "aria1234", time.Now(),
		newSessionStatus("aria1234", time.Now()), nil, dimRule)
	in.lt.enterTranscript()
	src := &fakeFormSource{snap: form.FromMap(formKeys(queueEntries()...))}
	v := &formView{src: src, open: map[string]bool{}, aria: "aria1234"}
	tr := in.lt.tr
	tr.command = func(line string) { in.execCommand(line) }
	tr.showLivePit("form show", v, false)
	tr.pit.lines(100, 20)
	unfoldAll(tr, v)
	focusRow(t, tr, v, "queues.queue-2.a.priority")
	for _, b := range []byte(":sort-by-key") {
		tr.key(b)
	}
	tr.key('\r')
	if !tr.pit.open() {
		t.Fatal("the colon line closed the pit")
	}
	if got := rowsUnder(v, "queues.queue-2."); got != "b,a,c" {
		t.Fatalf("sort-by-key typed on the colon line gave %s, want b,a,c", got)
	}
}
