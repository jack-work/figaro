package store

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/turns"
)

type figIRLog struct {
	arialog.Log[message.Message]
	backend *XwalBackend
	ariaID  string

	mu sync.Mutex
}

const roundLookback = 64

const (
	toolClosedNotice = "tool call closed without a result (interrupt, fork, or fault)"
	lateResultNotice = "a tool result arrived after its call was closed"
)

func (l *figIRLog) Append(e arialog.Entry[message.Message]) (arialog.Entry[message.Message], error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.opens(); err != nil {
		return arialog.Entry[message.Message]{}, err
	}
	pending := l.openInvokes()

	results, others := splitToolResults(e.Payload)
	var late []message.Content

	switch {
	case len(results) > 0:
		matched := map[string]bool{}
		for _, r := range results {
			if isOpen(pending, r.ToolCallID) {
				matched[r.ToolCallID] = true
			} else {
				late = append(late, r)
			}
		}
		// Late blocks leave the message (unmatched on the wire is a hard error)
		// and come back as a system note below.
		if len(late) > 0 {
			e.Payload.Content = keepContent(e.Payload.Content, func(c message.Content) bool {
				return c.Type != message.ContentToolResult || matched[c.ToolCallID]
			})
		}
		// Anything still open is closed in this very message: a provider wants
		// the results immediately after the call.
		for _, inv := range pending {
			if !matched[inv.ToolCallID] {
				e.Payload.Content = append(e.Payload.Content,
					message.ToolResultContent(inv.ToolCallID, inv.ToolName, toolClosedNotice, true))
			}
		}

	case len(pending) > 0 && !message.IsCeremonial(e.Payload):
		// A message that is not the awaited results. Close the calls first.
		closing := message.Message{Role: message.RoleInput}
		for _, inv := range pending {
			closing.Content = append(closing.Content,
				message.ToolResultContent(inv.ToolCallID, inv.ToolName, toolClosedNotice, true))
		}
		if _, err := l.write(arialog.Entry[message.Message]{Payload: closing}); err != nil {
			return arialog.Entry[message.Message]{}, err
		}
	}
	_ = others

	stamped, err := l.write(e)
	if err != nil {
		return stamped, err
	}

	for _, r := range late {
		note := message.Message{Role: message.RoleSystem, Content: []message.Content{
			message.TextContent(fmt.Sprintf("%s: tool %q (id %s) returned after the call was closed. Its output follows.\n\n%s",
				lateResultNotice, r.ToolName, r.ToolCallID, r.Text)),
		}}
		if _, err := l.write(arialog.Entry[message.Message]{Payload: note}); err != nil {
			return stamped, err
		}
	}
	return stamped, nil
}

func (l *figIRLog) opens() error {
	if l.backend == nil {
		return nil
	}
	return l.backend.store.channelsOpen(l.ariaID, chanIR, chanForm)
}

func GuardIR(inner arialog.Log[message.Message]) arialog.Log[message.Message] {
	return &figIRLog{Log: inner}
}

func (l *figIRLog) TailAfter(lt uint64) ([]arialog.Entry[message.Message], int) {
	return arialog.TailAfter(l.Log, lt)
}

func (l *figIRLog) Extent() (arialog.Extent[message.Message], error) { return arialog.ExtentOf(l.Log) }

func (l *figIRLog) HidesOwnRows() bool { return arialog.ViewHidesOwnRows(l.Log) }

func (l *figIRLog) TailSnapshot(n int) []arialog.Entry[message.Message] {
	return arialog.TailSnapshot(l.Log, n)
}

func (l *figIRLog) ScanRange(from, to uint64, yield func(arialog.Entry[message.Message]) bool) {
	arialog.Scan(l.Log, from, to, yield)
}

func (l *figIRLog) CloseOpenToolCalls() (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.opens(); err != nil {
		return 0, err
	}
	pending := l.openInvokes()
	if len(pending) == 0 {
		return 0, nil
	}
	closing := message.Message{Role: message.RoleInput}
	for _, inv := range pending {
		closing.Content = append(closing.Content,
			message.ToolResultContent(inv.ToolCallID, inv.ToolName, toolClosedNotice, true))
	}
	n := len(pending)
	if _, err := l.write(arialog.Entry[message.Message]{Payload: closing}); err != nil {
		return 0, err
	}
	return n, nil
}

func (l *figIRLog) write(e arialog.Entry[message.Message]) (arialog.Entry[message.Message], error) {
	e.Payload.TurnID = l.turnIDFor(e.Payload)
	stamped, err := l.Log.Append(e)
	if err != nil || l.backend == nil {
		return stamped, err
	}
	l.backend.wroteTo(l.ariaID, time.Now().UnixMilli())
	// The IR entry is canonical and has landed; translations are derived and
	// follow. A torn translator frame is truncated at open, so a translation is
	// whole or absent, and an absent one is rebuilt by the next catch-up.
	if fold := l.backend.studyFolder.Load(); fold != nil {
		if err := (*fold)(l.ariaID, l.Log, stamped); err != nil {
			slog.Warn("study rows: not delivered", "aria", l.ariaID, "lt", stamped.LT, "err", err)
		}
	}
	l.backend.translateOnAppend(l.ariaID, l.Log, stamped)
	return stamped, nil
}

// openInvokes reads what is open from the log at every append, bounded to the
// round and never cached: a cached copy is a second answer that can disagree.
func (l *figIRLog) openInvokes() []message.Content {
	return outstandingInvokes(arialog.TailSnapshot(l.Log, roundLookback))
}

func isOpen(pending []message.Content, id string) bool {
	for _, c := range pending {
		if c.ToolCallID == id {
			return true
		}
	}
	return false
}

// outstandingInvokes: rows is a tail, not a history.
func outstandingInvokes(rows []arialog.Entry[message.Message]) []message.Content {
	at := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if len(assistantInvokes(rows[i].Payload)) > 0 {
			at = i
			break
		}
	}
	if at < 0 {
		return nil
	}
	answered := map[string]bool{}
	for _, e := range rows[at+1:] {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult {
				answered[c.ToolCallID] = true
			}
		}
	}
	var open []message.Content
	for _, inv := range assistantInvokes(rows[at].Payload) {
		if !answered[inv.ToolCallID] {
			open = append(open, inv)
		}
	}
	return open
}

func assistantInvokes(m message.Message) []message.Content {
	if m.Role != message.RoleOutput {
		return nil
	}
	var out []message.Content
	for _, c := range m.Content {
		if c.Type == message.ContentToolInvoke {
			out = append(out, c)
		}
	}
	return out
}

func splitToolResults(m message.Message) (results, others []message.Content) {
	for _, c := range m.Content {
		if c.Type == message.ContentToolResult {
			results = append(results, c)
		} else {
			others = append(others, c)
		}
	}
	return results, others
}

func keepContent(in []message.Content, keep func(message.Content) bool) []message.Content {
	out := in[:0:0]
	for _, c := range in {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

func (b *XwalBackend) UnmatchedToolCalls(ariaID string) (int, error) {
	h, err := b.handle(ariaID)
	if err != nil {
		return 0, err
	}
	if err := b.store.channelsOpen(ariaID, chanIR); err != nil {
		return 0, err
	}
	return len(unansweredInvokes(h.ir.Read())), nil
}

// duplicateResults: a second result for one invoke has nothing to pair with
// and the provider refuses the whole history. Entry LT and block, in log order.
func duplicateResults(rows []arialog.Entry[message.Message]) []struct {
	LT    uint64
	Block message.Content
} {
	seen := map[string]bool{}
	var out []struct {
		LT    uint64
		Block message.Content
	}
	for _, e := range rows {
		for _, c := range e.Payload.Content {
			if c.Type != message.ContentToolResult || c.ToolCallID == "" {
				continue
			}
			if seen[c.ToolCallID] {
				out = append(out, struct {
					LT    uint64
					Block message.Content
				}{e.LT, c})
				continue
			}
			seen[c.ToolCallID] = true
		}
	}
	return out
}

func unansweredInvokes(rows []arialog.Entry[message.Message]) []message.Content {
	answered := map[string]bool{}
	for _, e := range rows {
		for _, c := range e.Payload.Content {
			if c.Type == message.ContentToolResult {
				answered[c.ToolCallID] = true
			}
		}
	}
	var open []message.Content
	for _, e := range rows {
		for _, inv := range assistantInvokes(e.Payload) {
			if !answered[inv.ToolCallID] {
				open = append(open, inv)
			}
		}
	}
	return open
}

func (b *XwalBackend) RepairToolCalls(ariaID string) (int, error) {
	h, err := b.handle(ariaID)
	if err != nil {
		return 0, err
	}
	guard := &figIRLog{Log: h.ir, backend: b, ariaID: ariaID}
	if err := guard.opens(); err != nil {
		return 0, err
	}
	open := unansweredInvokes(h.ir.Read())
	if len(open) == 0 {
		return 0, nil
	}
	closing := message.Message{Role: message.RoleInput}
	for _, inv := range open {
		closing.Content = append(closing.Content,
			message.ToolResultContent(inv.ToolCallID, inv.ToolName, toolClosedNotice, true))
	}
	if _, err := guard.write(arialog.Entry[message.Message]{Payload: closing}); err != nil {
		return 0, err
	}
	return len(open), nil
}

// turnIDFor: no record reaches the log without a turn id. The rule is
// turns.StampIDs' own applied to one record, and the tail is the previous
// record. A caller-supplied id is kept: a steering message or a tool result
// belongs to the turn that provoked it.
func (l *figIRLog) turnIDFor(m message.Message) uint64 {
	if m.TurnID != 0 {
		return m.TurnID
	}
	var prev uint64
	if tail, ok := l.Log.PeekTail(); ok {
		prev = tail.Payload.TurnID
	}
	if turns.Opens(m) {
		return prev + 1
	}
	// Zero is not a failure to stamp: a record before the first prompt belongs
	// to no turn, and says so in its bytes.
	return prev
}
