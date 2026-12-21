package anthropic

import (
	"bytes"
	"encoding/json"
	"iter"

	"github.com/jack-work/figaro/internal/provider"
)

var toolResultToken = []byte(`"tool_result"`)

func dropDuplicateResultsSeq(in provider.RowSeq) provider.RowSeq {
	return func(yield func(json.RawMessage, uint64) bool) {
		seen := map[string]bool{}
		in(func(row json.RawMessage, lt uint64) bool {
			if !bytes.Contains(row, toolResultToken) {
				return yield(row, lt)
			}
			if refs, ok := scanBlocks(row); ok && !repeatsResult(refs, seen) {
				for _, b := range refs {
					if b.typ == "tool_result" && b.toolUseID != "" {
						seen[b.toolUseID] = true
					}
				}
				return yield(row, lt)
			}
			var m nativeMessage
			if json.Unmarshal(row, &m) != nil {
				return yield(row, lt)
			}
			keep := make([]nativeBlock, 0, len(m.Content))
			dropped := false
			for _, b := range m.Content {
				if b.Type == "tool_result" && b.ToolUseID != "" {
					if seen[b.ToolUseID] {
						dropped = true
						continue
					}
					seen[b.ToolUseID] = true
				}
				keep = append(keep, b)
			}
			if !dropped {
				return yield(row, lt)
			}
			if len(keep) == 0 {
				return true
			}
			m.Content = keep
			fixed, err := json.Marshal(m)
			if err != nil {
				return yield(row, lt)
			}
			return yield(fixed, lt)
		})
	}
}

var toolUseToken = []byte(`"tool_use"`)

func pairToolCallsSeq(in provider.RowSeq) provider.RowSeq {
	in = coalesceRowsSeq(in)
	return func(yield func(json.RawMessage, uint64) bool) {
		var (
			open    []string
			held    json.RawMessage
			heldLT  uint64
			have    bool
			stopped bool
		)
		emit := func(row json.RawMessage, lt uint64) bool {
			if !yield(row, lt) {
				stopped = true
				return false
			}
			return true
		}
		release := func() bool {
			if !have || !emit(held, heldLT) {
				return false
			}
			if len(open) == 0 {
				return true
			}
			closing, err := closingResultsRow(open)
			open = nil
			if err != nil {
				return true
			}
			return emit(closing, heldLT)
		}
		in(func(row json.RawMessage, lt uint64) bool {
			answered, calls, rewritten, skip := pairRow(row, open)
			open = remaining(open, answered)
			if have && !release() {
				return false
			}
			have = false
			if skip {
				return true
			}
			if rewritten != nil {
				row = rewritten
			}
			held, heldLT, have, open = row, lt, true, calls
			return true
		})
		if !stopped {
			release()
		}
	}
}

func pairRow(row json.RawMessage, open []string) (answered, calls []string, rewritten json.RawMessage, skip bool) {
	if !bytes.Contains(row, toolResultToken) && !bytes.Contains(row, toolUseToken) {
		return nil, nil, nil, false
	}
	if refs, ok := scanBlocks(row); ok && answersOnly(refs, open) {
		for _, b := range refs {
			switch {
			case b.typ == "tool_result" && b.toolUseID != "":
				answered = append(answered, b.toolUseID)
			case b.typ == "tool_use" && b.id != "":
				calls = append(calls, b.id)
			}
		}
		return answered, calls, nil, false
	}
	var m nativeMessage
	if json.Unmarshal(row, &m) != nil {
		return nil, nil, nil, false
	}
	keep := make([]nativeBlock, 0, len(m.Content))
	dropped := false
	for _, b := range m.Content {
		switch {
		case b.Type == "tool_result" && b.ToolUseID != "":
			if !contains(open, b.ToolUseID) {
				dropped = true
				continue
			}
			answered = append(answered, b.ToolUseID)
		case b.Type == "tool_use" && b.ID != "":
			calls = append(calls, b.ID)
		}
		keep = append(keep, b)
	}
	if !dropped {
		return answered, calls, nil, false
	}
	if len(keep) == 0 {
		return answered, calls, nil, true
	}
	m.Content = keep
	fixed, err := json.Marshal(m)
	if err != nil {
		return answered, calls, nil, false
	}
	return answered, calls, fixed, false
}

func repeatsResult(refs []blockRef, seen map[string]bool) bool {
	mine := map[string]bool{}
	for _, b := range refs {
		if b.typ != "tool_result" || b.toolUseID == "" {
			continue
		}
		if seen[b.toolUseID] || mine[b.toolUseID] {
			return true
		}
		mine[b.toolUseID] = true
	}
	return false
}

func answersOnly(refs []blockRef, open []string) bool {
	for _, b := range refs {
		if b.typ == "tool_result" && b.toolUseID != "" && !contains(open, b.toolUseID) {
			return false
		}
	}
	return true
}

func closingResultsRow(ids []string) (json.RawMessage, error) {
	blocks := make([]nativeBlock, 0, len(ids))
	for _, id := range ids {
		blocks = append(blocks, nativeBlock{
			Type: "tool_result", ToolUseID: id, IsError: true,
			Content: []nativeBlock{{Type: "text", Text: unclosedCallNotice}},
		})
	}
	return json.Marshal(nativeMessage{Role: "user", Content: blocks})
}

const unclosedCallNotice = "tool call was never closed; the turn ended first"

func contains(ids []string, id string) bool {
	for _, s := range ids {
		if s == id {
			return true
		}
	}
	return false
}

func remaining(open, answered []string) []string {
	if len(open) == 0 || len(answered) == 0 {
		return open
	}
	out := open[:0]
	for _, id := range open {
		if !contains(answered, id) {
			out = append(out, id)
		}
	}
	return out
}

func coalesceRowsSeq(in provider.RowSeq) provider.RowSeq {
	return func(yield func(json.RawMessage, uint64) bool) {
		var (
			held     json.RawMessage
			heldLT   uint64
			heldRole string
			have     bool
			stopped  bool
		)
		in(func(row json.RawMessage, lt uint64) bool {
			role := rowRole(row)
			if have && role != "" && role == heldRole {
				if merged, ok := joinRows(held, row, role); ok {
					held, heldLT = merged, lt
					return true
				}
			}
			if have && !yield(held, heldLT) {
				stopped = true
				return false
			}
			held, heldLT, heldRole, have = row, lt, role, true
			return true
		})
		if !stopped && have {
			yield(held, heldLT)
		}
	}
}

func markRowsSeq(in provider.RowSeq, tail *cacheControl, tags map[uint64]*cacheControl) provider.RowSeq {
	if tail == nil && len(tags) == 0 {
		return in
	}
	return func(yield func(json.RawMessage, uint64) bool) {
		next, stop := iter.Pull2(in)
		defer stop()
		row, lt, ok := next()
		for ok {
			nextRow, nextLT, more := next()
			last := !more
			if last && tail != nil {
				markRowTail(&row, tail)
			}
			if lt != 0 && (last || nextLT != lt) {
				if cc := tags[lt]; cc != nil {
					markRowTail(&row, cc)
				}
			}
			if !yield(row, lt) {
				return
			}
			row, lt, ok = nextRow, nextLT, more
		}
	}
}

func guideTailSeq(in provider.RowSeq, text string) provider.RowSeq {
	return func(yield func(json.RawMessage, uint64) bool) {
		var held []json.RawMessage
		var lts []uint64
		for row, lt := range in {
			if len(held) == 2 {
				if !yield(held[0], lts[0]) {
					return
				}
				held, lts = held[1:], lts[1:]
			}
			held, lts = append(held, row), append(lts, lt)
		}
		if len(held) == 0 {
			return
		}
		n := len(held) - 1
		guided, orphan := guideRow(held[n], text)
		held[n] = guided
		if orphan != nil && n > 0 {
			markRowTail(&held[n-1], orphan)
		}
		for i := range held {
			if !yield(held[i], lts[i]) {
				return
			}
		}
	}
}

func guideRow(row json.RawMessage, text string) (json.RawMessage, *cacheControl) {
	m := rowMessage(row)
	if m.Role != "user" || len(m.Content) == 0 {
		return row, nil
	}
	for i, b := range m.Content {
		if b.Type != "tool_result" {
			continue
		}
		var inner []nativeBlock
		if raw, err := json.Marshal(b.Content); err == nil && json.Unmarshal(raw, &inner) == nil {
			m.Content[i].Content = inner
		}
	}
	before := len(m.Content)
	m.Content = placeReminders(m.Content, text)
	var orphan *cacheControl
	if len(m.Content) == before {
		k := len(m.Content) - 1
		for k >= 0 && m.Content[k].Type != "tool_result" {
			k--
		}
		if k >= 0 && m.Content[k].CacheControl != nil {
			cc := m.Content[k].CacheControl
			m.Content[k].CacheControl = nil
			if k > 0 {
				m.Content[k-1].CacheControl = cc
			} else {
				orphan = cc
			}
		}
	}
	guided, err := json.Marshal(m)
	if err != nil {
		return row, nil
	}
	return guided, orphan
}
