package cli

// A ':' line is tokenized into argv and dispatched through the same
// cmdkit.Router the shell uses. Verbs that take over the terminal are overlaid
// instead.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/command"
	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/cmdkit"

	"github.com/jack-work/figaro/internal/config"
)

// tokenize splits like a shell: whitespace separates, quotes group, backslash
// escapes. No expansion.
func tokenize(line string) []string {
	var (
		out  []string
		cur  strings.Builder
		have bool
	)
	flush := func() {
		if have {
			out = append(out, cur.String())
			cur.Reset()
			have = false
		}
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch c {
		case ' ', '\t':
			flush()
		case '\\':
			if i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
				have = true
			}
		case '\'':
			have = true
			for i++; i < len(rs) && rs[i] != '\''; i++ {
				cur.WriteRune(rs[i])
			}
		case '"':
			have = true
			for i++; i < len(rs) && rs[i] != '"'; i++ {
				if rs[i] == '\\' && i+1 < len(rs) {
					i++
				}
				cur.WriteRune(rs[i])
			}
		default:
			cur.WriteRune(c)
			have = true
		}
	}
	flush()
	return out
}

func pagerVerb(word string) command.Command {
	c, _ := command.Pager(word)
	return c
}

func hostedByPager(word string) bool {
	switch pagerVerb(word).Pager {
	case command.Hosted, command.Refused:
		return true
	}
	return false
}

type formPit struct {
	name  string
	form  string
	bare  bool
	ready func(in *interactiveInput, v *formView)
}

func formPitFor(verb string) (formPit, bool) {
	switch verb {
	case "models":
		return formPit{name: "models", form: models.FormID}, true
	case "reaped":
		return formPit{name: "reaped", form: rpc.ReapedFormID, bare: true}, true
	case "ls", "list", "lsh":
		p, ok, _ := topologyFormPit([]string{verb})
		return p, ok
	case "troupe":
		return formPit{name: "troupe", form: rpc.TroupeFormID, bare: true, ready: (*interactiveInput).withMounts}, true
	case "recent":
		return formPit{name: "recent", form: rpc.RecentFormID, bare: true, ready: (*interactiveInput).withMounts}, true
	}
	return formPit{}, false
}

func opensPit(line string) bool {
	argv := tokenize(line)
	if len(argv) == 0 || isCommentVerb(line) || hostedByPager(argv[0]) {
		return false
	}
	if _, ok, _ := topologyFormPit(argv); ok {
		return true
	}
	_, _, ok := liveForm(argv)
	return ok
}

func readsKeyboard(argv []string) bool {
	return len(argv) > 1 && pagerVerb(argv[0]).Keyboard(argv[1])
}

func stateSubverb(word string) bool {
	state, _ := command.Shell("state")
	for _, ch := range state.Choices() {
		if ch.Name == word {
			return true
		}
	}
	return false
}

// liveForm decides whether argv is a form read; an empty spec means the aria on screen.
func liveForm(argv []string) (name, spec string, ok bool) {
	if len(argv) == 0 || (argv[0] != "form" && argv[0] != "state") {
		return "", "", false
	}
	rest := argv[1:]
	name = "form show"
	if len(rest) > 0 {
		switch {
		case rest[0] == "show" || rest[0] == "listen":
			name, rest = "form "+rest[0], rest[1:]
		case stateSubverb(rest[0]):
			return "", "", false
		}
	}
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--id" || a == "-i":
			if i+1 < len(rest) {
				return name, rest[i+1], true
			}
		case strings.HasPrefix(a, "--id="):
			return name, strings.TrimPrefix(a, "--id="), true
		case strings.HasPrefix(a, "-"):
			// A flag the pit cannot honour (-j wants a stdout) is a
			// command, not a view.
			return "", "", false
		default:
			return name, a, true
		}
	}
	return name, "", true
}

// runCommand is called with the render lock held: it may not take the lock or
// block, so it hands off.
func (in *interactiveInput) runCommand(line string) {
	var switchID uint64
	if switchesSubject(line) {
		switchID = in.lt.tr.switching
	}
	go in.execCommandAs(line, switchID)
}

func (in *interactiveInput) execCommand(line string) { in.execCommandAs(line, 0) }

func (in *interactiveInput) execCommandAs(line string, switchID uint64) {
	if in.replaying {
		in.liftSwitch(switchID)
		in.execOnTape(line)
		return
	}
	if isCommentVerb(line) {
		in.commandComment(line)
		return
	}
	argv := tokenize(line)
	if len(argv) == 0 {
		return
	}
	argv, err := dotGetArgs(argv)
	if err != nil {
		in.note(err.Error())
		return
	}
	verb := argv[0]
	switch {
	case verb == "login":
		in.openLoginPit(argv[1:])
		return
	case verb == "provider" && len(argv) > 1 && argv[1] == "login":
		in.openLoginPit(argv[2:])
		return
	case verb == "provider" && len(argv) == 3 && argv[1] == "logout":
		in.askLogout(argv[2])
		return
	}
	if hostedByPager(verb) {
		in.runOverlay(verb, argv[1:], switchID)
		return
	}
	if a, ok := actionCommand(verb); ok {
		in.runActionCommand(a, argv[1:])
		return
	}
	if p, ok, err := topologyFormPit(argv); ok {
		if err != nil {
			in.pitFailed(err.Error())
			return
		}
		in.openFormPit(p)
		return
	}
	if name, spec, ok := liveForm(argv); ok {
		in.runLive(name, spec)
		return
	}
	if in.editShownForm(argv) {
		return
	}
	if readsKeyboard(argv) {
		in.note(verb + " " + argv[1] + ": not available inside the pager (it reads the keyboard)")
		return
	}
	in.runThroughRouter(argv)
}

type overlayFunc func(in *interactiveInput, word string, args []string, switchID uint64)

var overlays map[string]overlayFunc

func init() {
	overlays = map[string]overlayFunc{
		"listen": func(in *interactiveInput, _ string, args []string, switchID uint64) {
			in.switchAsync(switchID, func(ctx context.Context) (string, error) {
				spec, err := oneSpec("listen", args)
				if err != nil {
					return "", err
				}
				return in.switchSubject(ctx, spec, false)
			})
		},
		"attend": func(in *interactiveInput, _ string, args []string, switchID uint64) {
			in.switchAsync(switchID, func(ctx context.Context) (string, error) {
				spec, err := oneSpec("attend", args)
				if err != nil {
					return "", err
				}
				return in.switchSubject(ctx, spec, true)
			})
		},
		"back":    func(in *interactiveInput, word string, args []string, _ uint64) { in.hopBy(word, args, -1) },
		"forward": func(in *interactiveInput, word string, args []string, _ uint64) { in.hopBy(word, args, 1) },
		"history": func(in *interactiveInput, _ string, _ []string, _ uint64) {
			if shellPID <= 0 || bindingDisabled() {
				in.noteErr("history: this pager attends no shell, so it has no history")
				return
			}
			in.openFormPit(formPit{name: "history", form: rpc.NavFormID(shellPID), bare: true})
		},
		"kill": func(in *interactiveInput, _ string, args []string, _ uint64) { in.askKill(args) },
		"send": func(in *interactiveInput, _ string, args []string, _ uint64) {
			in.commandAsync(func(ctx context.Context) (string, error) {
				return in.commandSend(ctx, args)
			})
		},
		"fork": func(in *interactiveInput, _ string, args []string, switchID uint64) {
			in.switchAsync(switchID, func(ctx context.Context) (string, error) {
				return in.commandFork(ctx, args)
			})
		},
		"new": func(in *interactiveInput, _ string, args []string, switchID uint64) {
			in.switchAsync(switchID, func(ctx context.Context) (string, error) {
				return in.commandNew(ctx, args)
			})
		},
		"succeed": func(in *interactiveInput, _ string, args []string, _ uint64) { in.commandSucceed(args) },
		"decide":  func(in *interactiveInput, _ string, args []string, _ uint64) { in.commandDecide(args) },
		"sort": func(in *interactiveInput, _ string, args []string, _ uint64) {
			in.mu.Lock()
			defer in.mu.Unlock()
			req, err := parseSortArgs(args)
			if err != nil {
				in.lt.tr.note(err.Error())
				return
			}
			in.lt.tr.runSort(req)
			in.lt.tr.render()
		},
		"notifications": func(in *interactiveInput, _ string, args []string, _ uint64) {
			in.mu.Lock()
			defer in.mu.Unlock()
			if len(args) > 0 && args[0] == "clear" {
				in.lt.tr.notes.clear()
				in.lt.tr.setCommandNote("notifications cleared")
				return
			}
			in.lt.tr.closePanels()
			in.lt.tr.openNotificationsPit()
			in.lt.tr.render()
		},
	}
}

func (in *interactiveInput) hopBy(word string, args []string, sign int) {
	n, err := hopCount(word, args)
	if err != nil {
		in.noteErr(err.Error())
		return
	}
	in.hopAria(sign * n)
}

func (in *interactiveInput) runOverlay(word string, args []string, switchID uint64) {
	if run, ok := overlayFor(word); ok {
		run(in, word, args, switchID)
		return
	}
	in.note(fmt.Sprintf("%s: not available inside the pager (%s)", word, pagerVerb(word).Refusal))
}

func overlayFor(word string) (overlayFunc, bool) {
	run, ok := overlays[pagerVerb(word).Name]
	return run, ok
}

func (in *interactiveInput) openFormPit(p formPit) {
	in.openLiveIf(p.name, p.form, false, p.keep(in))
}

func (p formPit) keep(in *interactiveInput) func(*formView) bool {
	if p.ready == nil {
		return nil
	}
	return func(v *formView) bool { p.ready(in, v); return true }
}

// routerMu serializes in-process router runs: the router's writers are
// package-level, and commands run on their own goroutines.
var routerMu sync.Mutex

// withSubject gives a command that accepts --id and was given no target the
// aria on screen; it never overrides a typed target.
func (in *interactiveInput) withSubject(argv []string) []string {
	if len(argv) == 0 {
		return argv
	}
	r := buildRouter("figaro", in.loaded)
	cmd, ok := r.Command(argv[0])
	if !ok || cmd.PassRaw {
		return argv
	}
	takesID := false
	for _, f := range cmd.Flags {
		if f.Long == "id" {
			takesID = true
			break
		}
	}
	if !takesID {
		return argv
	}
	for _, a := range argv[1:] {
		if a == "--id" || a == "-i" || strings.HasPrefix(a, "--id=") {
			return argv
		}
		if a == "--" {
			break
		}
	}
	id := in.currentID()
	if id == "" {
		return argv
	}
	return append(append([]string{}, argv...), "--id", id)
}

// pagerUncapped drops `list`'s row cap inside the pager; an explicit -a, -n or
// -j is left alone.
func pagerUncapped(argv []string) []string {
	if len(argv) == 0 {
		return argv
	}
	switch argv[0] {
	case "ls", "list", "lsh":
	default:
		return argv
	}
	for _, a := range argv[1:] {
		switch {
		case a == "--", a == "-a", a == "--all", a == "-j", a == "--json":
			return argv
		case a == "-n", a == "--limit", strings.HasPrefix(a, "-n"), strings.HasPrefix(a, "--limit="):
			return argv
		}
	}
	return append(append([]string{}, argv...), "--all")
}

func (in *interactiveInput) runThroughRouter(argv []string) {
	typed := strings.Join(argv, " ")
	argv = in.withSubject(pagerUncapped(argv))
	go func() {
		finished := in.progressIfSlow("…" + typed)
		out, code := in.routeCaptured(argv)
		finished()
		lines := splitOutputLines(out.text)
		switch {
		case len(lines) == 0 && code == 0:
			in.note(argv[0] + ": ok")
		case len(lines) == 0:
			in.note(fmt.Sprintf("%s: failed (%d)", argv[0], code))
		case len(lines) == 1:
			in.note(lines[0])
		default:
			in.mu.Lock()
			in.lt.setTranscriptCmdOut(strings.Join(argv, " "), out.rows(lines))
			in.mu.Unlock()
		}
	}()
}

// routeCaptured runs one command with the writers pointed at a buffer and die()
// turned into a recovered panic.
func (in *interactiveInput) routeCaptured(argv []string) (captured, int) {
	routerMu.Lock()
	defer routerMu.Unlock()

	var buf lockedBuffer
	r := buildRouter("figaro", in.loaded)
	r.Stdout = &buf
	r.Stderr = &buf

	code := 0
	func() {
		prevOut, prevErr := stdout, stderrw
		// The package's ordinary-output writer is swapped too: the router's
		// Stdout field only catches what the router itself prints.
		stdout, stderrw = &buf, &buf
		defer func() {
			stdout, stderrw = prevOut, prevErr
			if rec := recover(); rec != nil {
				if ep, ok := rec.(exitPanic); ok {
					code = int(ep)
					return
				}
				fmt.Fprintf(&buf, "panic: %v\n", rec)
				code = 1
			}
		}()
		code = r.Run(argv)
	}()
	return buf.captured(), code
}

// captured is what a command printed, plus the id each line is about, declared
// by the verb at write time (emitRow): never parsed back out of rendered text.
type captured struct {
	text  string
	arias map[int]listedAria
}

// A line with no id is chrome: not selectable.
func (c captured) rows(lines []string) []pitRow {
	out := make([]pitRow, 0, len(lines))
	for i, line := range lines {
		a := c.arias[i]
		out = append(out, pitRow{text: line, yank: a.name, id: a.id, aria: a.id, aside: a.aside, to: a.to})
	}
	return out
}

// lockedBuffer is safe for a verb that writes from a goroutine of its own.
type lockedBuffer struct {
	mu    sync.Mutex
	b     strings.Builder
	lines int
	arias map[int]listedAria
}

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines += strings.Count(string(p), "\n")
	return w.b.Write(p)
}

func (w *lockedBuffer) WriteRow(line string, a listedAria) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if a.id != "" {
		if w.arias == nil {
			w.arias = map[int]listedAria{}
		}
		w.arias[w.lines] = a
	}
	w.b.WriteString(line)
	w.b.WriteByte('\n')
	w.lines++
}

func (w *lockedBuffer) captured() captured {
	w.mu.Lock()
	defer w.mu.Unlock()
	return captured{text: w.b.String(), arias: w.arias}
}

func splitOutputLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// complete calls the same hidden `__complete` verb the shell scripts call,
// adding the aria on screen and a path fallback.
func (in *interactiveInput) complete(line string) []string {
	argv := tokenize(line)
	atBoundary := line == "" || strings.HasSuffix(line, " ")
	current := ""
	if !atBoundary && len(argv) > 0 {
		current = argv[len(argv)-1]
		argv = argv[:len(argv)-1]
	}
	if len(argv) == 0 && in.replaying {
		return matchPrefix([]string{
			cmdkit.Candidate("form", "the form as the tape recorded it (S)"),
			cmdkit.Candidate("notifications", "what figaro said, and what went wrong (space n)"),
		}, current)
	}
	if in.replaying {
		return nil
	}
	if len(argv) == 0 {
		verbs := append(buildRouter("figaro", in.loaded).CommandCandidates(),
			cmdkit.Candidate("at", "jump to a turn or node: at <turn>[.<node>]"),
			cmdkit.Candidate("notifications", "what figaro said, and what went wrong (space n)"))
		return matchPrefix(append(verbs, actionCandidates()...), current)
	}
	req := append([]string{"__complete", argv[0], "--describe", "--current", current, "--"}, argv[1:]...)
	// in.figaroID, not in.currentID(): the completer runs from dispatch, which
	// holds in.mu.
	completionSubject = in.figaroID
	out, _ := in.routeCaptured(req)
	completionSubject = ""
	answered := splitOutputLines(out.text)
	cands := matchPrefix(answered, current)
	if len(cands) == 0 && looksLikePath(current) {
		cands = pathCandidatesFor(&cmdkit.CompleteContext{Describe: true}, current, false)
	}
	if len(cands) == 0 {
		return answered
	}
	return cands
}

func commandVerbs(loaded *config.Loaded) []string {
	return buildRouter("figaro", loaded).CommandNames()
}

func matchPrefix(cands []string, prefix string) []string {
	out := cands[:0:0]
	for _, c := range cands {
		if c == "" {
			continue
		}
		if v, _ := cmdkit.SplitCandidate(c); strings.HasPrefix(v, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func commonPrefix(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	p := ss[0]
	for _, s := range ss[1:] {
		for !strings.HasPrefix(s, p) {
			p = p[:len(p)-1]
			if p == "" {
				return ""
			}
		}
	}
	return p
}

// oneSpec takes exactly one positional; joining words would make `:attend a b`
// an aria called "a b".
func oneSpec(verb string, args []string) (string, error) {
	switch len(args) {
	case 0:
		return "", nil
	case 1:
		return args[0], nil
	}
	return "", fmt.Errorf("%s takes one aria: %s <id|@role>[:<turn>]", verb, verb)
}

func (in *interactiveInput) runLive(name, spec string) { in.openLive(name, spec, false) }

// openLive dials off the input goroutine and installs under the render lock.
func (in *interactiveInput) openLive(name, spec string, full bool) {
	in.openLiveIf(name, spec, full, nil)
}

func (in *interactiveInput) openLiveIf(name, spec string, full bool, keep func(*formView) bool) {
	if spec == "" {
		spec = in.currentID()
	}
	if in.replaying {
		in.openTapeForm(name, spec, full, keep)
		return
	}
	finished := func() {}
	if !full {
		finished = in.progressIfSlow("…" + name + " " + spec)
	}
	go func() {
		acli, err := in.angelus()
		if err != nil {
			finished()
			in.pitFailed(name + ": " + err.Error())
			return
		}
		view, closeView, err := openFormView(acli, spec, in.loaded, in.renderLocked)
		if err != nil {
			finished()
			in.pitFailed(name + ": " + err.Error())
			return
		}
		view.subject = in.subjectState()
		if view.opener == nil && view.view == nil {
			view.opener = in.mountForm
		}
		if keep != nil && !keep(view) {
			finished()
			in.pitFailed("")
			closeView()
			return
		}
		finished()
		in.installFormView(name, view, closeView, full)
	}()
}

func (in *interactiveInput) installFormView(name string, view *formView, closeView func(), full bool) {
	view.closeConn = closeView
	view.repaint = in.renderLocked
	view.change = func() { pitChange(in.lt.tr) }
	view.clear = func() bool { return pitClear(in.lt.tr) }
	view.act = func(a rpc.ViewAction) { pitAct(in, a, in.actOnDaemon) }
	in.mu.Lock()
	in.installLivePit(name, view, full)
	in.mu.Unlock()
}

func (in *interactiveInput) subjectState() func() form.Snapshot {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.subjectStateLocked()
}

func (in *interactiveInput) subjectStateLocked() func() form.Snapshot {
	bound := in.bound
	if bound == nil {
		return nil
	}
	return func() form.Snapshot {
		snap, _, _ := bound.state()
		return snap
	}
}

func (in *interactiveInput) installLivePit(name string, view *formView, full bool) {
	if view.subject == nil {
		view.subject = in.subjectStateLocked()
	}
	view.focus = func(id string) {
		in.mu.Lock()
		defer in.mu.Unlock()
		t := in.lt.tr
		if t.pit.live != cmdkit.LiveView(view) {
			return
		}
		t.pit.refreshLive(t.w)
		t.pit.focusSubtree(id)
		t.render()
	}
	at := view.seekMarked()
	t := in.lt.tr
	t.beginBatch()
	t.showLivePit(name, view, full)
	if at != "" {
		t.pit.refreshLive(t.w)
		t.pit.focusSubtree(at)
	}
	t.pitArrived()
	t.endBatch()
}

func (in *interactiveInput) renderLocked() {
	in.mu.Lock()
	in.lt.render()
	in.mu.Unlock()
}

const progressDelay = 150 * time.Millisecond

func (in *interactiveInput) progressIfSlow(msg string) (finished func()) {
	var mu sync.Mutex
	done := false
	timer := time.AfterFunc(progressDelay, func() {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			in.progress(msg)
		}
	})
	return func() {
		mu.Lock()
		done = true
		mu.Unlock()
		timer.Stop()
	}
}

func hopCount(verb string, args []string) (int, error) {
	switch len(args) {
	case 0:
		return 1, nil
	case 1:
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 {
			return 0, fmt.Errorf("%s takes a count of 1 or more, not %q", verb, args[0])
		}
		return n, nil
	}
	return 0, fmt.Errorf("%s takes at most a count", verb)
}
