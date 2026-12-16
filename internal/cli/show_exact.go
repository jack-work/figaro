package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/sdk/aria"
)

type exactTarget struct {
	id      string
	turn    uint64
	block   int
	byBlock bool
}

type exactRefusedFlag struct {
	name string
	why  string
}

const (
	exactOneTurn    = "--exact prints one turn, named by <id>:<turn>"
	exactExactBytes = "--exact prints the stored bytes and nothing else"
)

var exactRefusedFlags = []exactRefusedFlag{
	{"-j", exactExactBytes},
	{"-v", exactExactBytes},
	{"-l", exactExactBytes},
	{"-o", exactExactBytes},
	{"--max-bytes", exactExactBytes},
	{"-n", exactOneTurn},
	{"-a", exactOneTurn},
	{"--from", exactOneTurn},
	{"--to", exactOneTurn},
	{"--before", exactOneTurn},
}

func parseExactTarget(spec string, given map[string]bool) (exactTarget, error) {
	for _, f := range exactRefusedFlags {
		if given[f.name] {
			return exactTarget{}, fmt.Errorf("%s is refused with --exact: %s", f.name, f.why)
		}
	}
	if !strings.Contains(spec, ":") {
		return exactTarget{}, fmt.Errorf("--exact needs <id>:<turn>: %s", exactOneTurn)
	}
	trunk, at, err := parseTarget(spec)
	if err != nil {
		return exactTarget{}, err
	}
	if at.turn == 0 {
		return exactTarget{}, fmt.Errorf("--exact needs a turn number in %q, not head: %s", spec, exactOneTurn)
	}
	if at.hasNode && at.node < 0 {
		return exactTarget{}, fmt.Errorf("%d.%d is the question, not a block of the reply: --exact prints one prose block", at.turn, at.node)
	}
	return exactTarget{id: trunk, turn: at.turn, block: at.node, byBlock: at.hasNode}, nil
}

func readExactTurn(ctx context.Context, read pageReader, figaroID string, turn uint64) (aria.TurnPart, error) {
	w, err := gatherForward(ctx, read, figaroID, showOpts{from: int(turn), to: int(turn), before: -1})
	if err != nil {
		return aria.TurnPart{}, err
	}
	var found []aria.TurnPart
	for _, t := range w.turns {
		if t.ID == turn {
			found = append(found, t)
		}
	}
	switch {
	case len(found) == 0:
		return aria.TurnPart{}, fmt.Errorf("aria %s has no turn %d", figaroID, turn)
	case len(found) > 1:
		return aria.TurnPart{}, fmt.Errorf("turn %d came back in %d separate pieces", turn, len(found))
	}
	t := found[0]
	if t.From != 0 || t.ClippedHead || t.ClippedTail {
		return aria.TurnPart{}, fmt.Errorf("turn %d was read partially (%d node(s) from node %d)", turn, len(t.Nodes), t.From)
	}
	if !t.Sealed || t.Live != nil {
		return aria.TurnPart{}, fmt.Errorf("turn %d is still running: wait until it is sealed", turn)
	}
	return t, nil
}

func isReplyProse(n livedoc.Node) bool {
	return n.Type == livedoc.NodeProse && n.Role != livedoc.RoleInput
}

func exactBlock(t aria.TurnPart, block int, byBlock bool) (string, error) {
	if byBlock {
		if block >= len(t.Nodes) {
			return "", fmt.Errorf("turn %d has no block %d.%d: it holds %d block(s)", t.ID, t.ID, block, len(t.Nodes))
		}
		n := t.Nodes[block]
		if !isReplyProse(n) {
			return "", fmt.Errorf("block %d.%d is %s, not prose of the reply", t.ID, block, exactNodeKind(n))
		}
		return n.Markdown, nil
	}
	var picks []int
	for i, n := range t.Nodes {
		if isReplyProse(n) {
			picks = append(picks, i)
		}
	}
	switch len(picks) {
	case 1:
		return t.Nodes[picks[0]].Markdown, nil
	case 0:
		return "", fmt.Errorf("turn %d has no prose block in its reply", t.ID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "turn %d has %d prose blocks; name one as <id>:<turn>.<block>:", t.ID, len(picks))
	for _, i := range picks {
		fmt.Fprintf(&b, "\n  %d.%d  %s", t.ID, i, exactFirstLine(t.Nodes[i].Markdown))
	}
	return "", fmt.Errorf("%s", b.String())
}

func exactNodeKind(n livedoc.Node) string {
	if n.Type == livedoc.NodeProse {
		return "prose of the question"
	}
	return "a " + string(n.Type) + " block"
}

const exactFirstLineRunes = 72

func exactFirstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimLeft(s, " \t\r\n"), "\n")
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, line)
	if r := []rune(line); len(r) > exactFirstLineRunes {
		return string(r[:exactFirstLineRunes]) + "…"
	}
	return line
}

func fencedChanges(text string) bool {
	var buf bytes.Buffer
	fw := &fenceWriter{w: &buf}
	_, _ = io.WriteString(fw, text)
	_ = fw.Flush()
	return buf.String() != text
}

func exactText(ctx context.Context, read pageReader, figaroID string, target exactTarget, logged bool) (string, error) {
	t, err := readExactTurn(ctx, read, figaroID, target.turn)
	if err != nil {
		return "", err
	}
	text, err := exactBlock(t, target.block, target.byBlock)
	if err != nil {
		return "", err
	}
	if logged && fencedChanges(text) {
		return "", fmt.Errorf("turn %d holds a reserved tag that show fences on a log aria, so its bytes cannot be printed exactly", target.turn)
	}
	return text, nil
}

func runShowExact(loaded *config.Loaded, spec string, given map[string]bool) {
	target, err := parseExactTarget(spec, given)
	if err != nil {
		dieUsage("show: %s", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	acli := mustConnectAngelus(loaded)
	defer acli.Close()

	figaroID := target.id
	if figaroID == "" {
		r, err := resolveBinding(ctx, acli, shellPID)
		if err != nil {
			die("resolve: %s", err)
		}
		if !r.Found {
			die("no figaro bound to this shell")
		}
		figaroID = r.FigaroID
	}
	snap, _ := softFormSnapshot(loaded, figaroID)
	text, err := exactText(ctx, acli.Read, figaroID, target, form.IsLog(snap))
	if err != nil {
		die("show %s:%d --exact: %s; nothing printed", figaroID, target.turn, err)
	}
	if _, err := io.WriteString(stdout, text); err != nil {
		die("show --exact: %s", err)
	}
}
