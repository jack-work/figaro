package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/command"
	"github.com/jack-work/figaro/api/form"
)

func actionCommandRig(t *testing.T) (*interactiveInput, *[]int) {
	t.Helper()
	in := &interactiveInput{mu: new(renderLock)}
	in.lt = newLivelogTurn(newFrameTape(100, 30), 100, 30, &renderSettings{}, "aria1234", time.Now(),
		newSessionStatus("aria1234", time.Now()), nil, dimRule)
	in.lt.enterTranscript()
	var asked []int
	in.lt.tr.openStudies = func(tab int) { asked = append(asked, tab) }
	return in, &asked
}

func TestNoActionNameIsAlsoAVerbOrAnAlias(t *testing.T) {
	words := map[string]string{}
	for _, c := range command.All() {
		for _, n := range c.Names() {
			words[n] = c.Name
		}
		for _, n := range c.PagerAliases {
			words[n] = c.Name
		}
	}
	for _, a := range keyActions {
		if verb, clash := words[a.name]; clash {
			t.Errorf("action %s is also the word of verb %s", a.name, verb)
		}
	}
}

func TestColonStudiesDoesWhatTheKeyDoes(t *testing.T) {
	in, asked := actionCommandRig(t)
	in.execCommand("studies")
	in.lt.tr.pitFailed()
	in.execCommand("studies 3")
	in.lt.tr.pitFailed()
	if len(*asked) != 2 || (*asked)[0] != -1 || (*asked)[1] != 2 {
		t.Fatalf("asked %v", *asked)
	}
	if in.lt.tr.actionArg != 0 {
		t.Fatalf("the count outlived the command: %d", in.lt.tr.actionArg)
	}
}

func TestAnActionCommandRefusesWhatItDoesNotTake(t *testing.T) {
	in, asked := actionCommandRig(t)
	in.execCommand("studies 0")
	in.execCommand("studies x")
	in.execCommand("studies 1 2")
	in.execCommand("top 2")
	if got := newestNote(in); !strings.Contains(got, "top takes no argument") {
		t.Fatalf("no refusal of the argument: %q", got)
	}
	if len(*asked) != 0 {
		t.Fatalf("a refused command acted: %v", *asked)
	}
}

func TestAnActionCommandSaysWhenItMeansNothingInTheMode(t *testing.T) {
	in, _ := actionCommandRig(t)
	in.execCommand("branch-open")
	if got := newestNote(in); !strings.Contains(got, "branch-open: means nothing in") {
		t.Fatalf("no refusal in the notes: %q", got)
	}
}

func TestColonSortByKeyTakesACountLikeTheKey(t *testing.T) {
	in := &interactiveInput{mu: new(renderLock)}
	in.lt = newLivelogTurn(newFrameTape(100, 30), 100, 30, &renderSettings{}, "aria1234", time.Now(),
		newSessionStatus("aria1234", time.Now()), nil, dimRule)
	in.lt.enterTranscript()
	src := &fakeFormSource{snap: form.FromMap(formKeys(queueEntries()...))}
	v := &formView{src: src, open: map[string]bool{}, aria: "aria1234"}
	tr := in.lt.tr
	tr.showLivePit("form show", v, false)
	tr.pit.lines(100, 20)
	tr.key('z')
	tr.key('R')
	v.Items(100)
	tr.pit.lines(100, 20)
	if !tr.pit.focus("queues.queue-2.a.priority") {
		t.Fatal("no row to sort by")
	}
	in.execCommand("sort-by-key 2")
	in.execCommand("sort-by-key 2")
	if got := rowsUnder(v, "queues."); got != "queue-2,queue" {
		t.Fatalf(":sort-by-key 2 twice gave %s", got)
	}
	in.execCommand("sort-reset 2")
	if got := rowsUnder(v, "queues."); got != "queue,queue-2" {
		t.Fatalf(":sort-reset 2 gave %s", got)
	}
}

func newestNote(in *interactiveInput) string {
	items := in.lt.tr.notes.newestFirst()
	if len(items) == 0 {
		return ""
	}
	return items[0].text
}

func TestTheColonLineCompletesActionNamesAndTheCLIDoesNotKnowThem(t *testing.T) {
	in, _ := actionCommandRig(t)
	got := strings.Join(in.complete("stud"), "\n")
	if !strings.Contains(got, "studies") {
		t.Fatalf("stud completed to %q", got)
	}
	if c, ok := command.Shell("studies"); ok {
		t.Fatalf("studies reached the CLI as %s", c.Name)
	}
	if c, ok := command.Pager("studies"); ok {
		t.Fatalf("studies entered the verb table as %s", c.Name)
	}
}
