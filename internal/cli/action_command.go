package cli

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jack-work/figaro/api/command"
	"github.com/jack-work/figaro/internal/cmdkit"
)

func actionCommand(word string) (*keyAction, bool) {
	if _, verb := command.Pager(word); verb {
		return nil, false
	}
	a, ok := actionByName[word]
	return a, ok
}

func actionCommandNames() []string {
	names := make([]string, 0, len(keyActions))
	for _, a := range keyActions {
		names = append(names, a.name)
	}
	sort.Strings(names)
	return names
}

func actionCandidates() []string {
	names := actionCommandNames()
	out := make([]string, 0, len(names))
	for _, name := range names {
		if _, verb := command.Pager(name); verb {
			continue
		}
		out = append(out, cmdkit.Candidate(name, actionSummary(name, 0, false)))
	}
	return out
}

func actionCountArg(a *keyAction, args []string) (int, error) {
	if len(args) == 0 {
		return 0, nil
	}
	if d := defaultDocs.actions[a.name]; !d.count && !d.repeat {
		return 0, fmt.Errorf("%s takes no argument", a.name)
	}
	if len(args) > 1 {
		return 0, fmt.Errorf("%s takes one count", a.name)
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 1 || n > 999 {
		return 0, fmt.Errorf("%s: %q is not a count from 1 to 999", a.name, args[0])
	}
	return n, nil
}

var jumpsToASender = map[string]int{"typed-next": 1, "typed-prev": -1}

func (in *interactiveInput) runActionCommand(a *keyAction, args []string) {
	dir, named := jumpsToASender[a.name]
	sender := strings.Join(args, " ")
	if named {
		args = nil
	}
	n, err := actionCountArg(a, args)
	if err != nil {
		in.noteErr(err.Error())
		return
	}
	in.mu.Lock()
	tr := in.lt.tr
	mode := tr.mode()
	impl := a.implIn(mode)
	if n > 0 {
		tr.keyCount = n
	}
	if impl == nil {
		in.mu.Unlock()
		in.noteErr(fmt.Sprintf("%s: means nothing in %s", a.name, modeName(mode)))
		return
	}
	if impl.pager != nil {
		counted(a.name, impl.pager)(tr)
		tr.keyCount = 0
		tr.render()
		in.mu.Unlock()
		in.pageTranscript()
		return
	}
	in.mu.Unlock()
	if named {
		in.travel(dir, func(delta int) { in.jumpTypedBy(sender, delta) })
		in.pageTranscript()
		return
	}
	impl.input(in, keyEvent{mode: mode})
	in.pageTranscript()
}
