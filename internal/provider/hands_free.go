package provider

import (
	"encoding/json"
	"iter"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/turns"
)

const HandsFreeStyle = "Answer the latest spoken request first in one or two short sentences. If work will take time, say what you’re checking, then do it. Delegate independent slow parts when useful. Accept corrections immediately. Give one short progress update only when it helps. Don’t read code, links or tool output aloud unless asked. Distinguish started from finished."

func HandsFreeLabel(c message.Content) string {
	if !c.HandsFree || c.Text == "" {
		return ""
	}
	return Reminder("hands-free", "spoken")
}

func HandsFreeGuidance() string {
	return Reminder("hands-free-reply", HandsFreeStyle)
}

const spokenTailPage = 32

func SpokenTail(log arialog.Log[message.Message]) bool {
	if log == nil {
		return false
	}
	return SpokenTurn(func(yield func(message.Message) bool) {
		tail, ok := log.PeekTail()
		if !ok {
			return
		}
		if !yield(tail.Payload) {
			return
		}
		before := tail.LT
		for before > 0 {
			page, _ := log.ReadPage(0, before, spokenTailPage)
			if len(page) == 0 {
				return
			}
			for i := len(page) - 1; i >= 0; i-- {
				if !yield(page[i].Payload) {
					return
				}
			}
			before = page[0].LT
		}
	})
}

func SpokenTurn(newestFirst iter.Seq[message.Message]) bool {
	for m := range newestFirst {
		if m.Role != message.RoleInput {
			continue
		}
		for i := len(m.Content) - 1; i >= 0; i-- {
			c := m.Content[i]
			if c.Type != message.ContentProse || c.Text == "" {
				continue
			}
			if c.HandsFree {
				return true
			}
			if speaker(c) {
				return false
			}
		}
		if turns.Opens(m) && !onlyResumes(m) {
			return false
		}
	}
	return false
}

func speaker(c message.Content) bool {
	if c.Delivery != "" || c.Sender == message.ResumeSender || c.Sender == message.SuccessionSender {
		return false
	}
	_, _, figaro := figaroSender(c.Sender)
	return !figaro
}

func onlyResumes(m message.Message) bool {
	for _, c := range m.Content {
		if c.Type == message.ContentProse && c.Text != "" && c.Sender != message.ResumeSender {
			return false
		}
	}
	return true
}

func MapTailRow(rows RowSeq, f func(json.RawMessage) json.RawMessage) RowSeq {
	if rows == nil {
		return nil
	}
	return func(yield func(json.RawMessage, uint64) bool) {
		var (
			held   json.RawMessage
			heldLT uint64
			have   bool
		)
		for row, lt := range rows {
			if have && !yield(held, heldLT) {
				return
			}
			held, heldLT, have = row, lt, true
		}
		if have {
			yield(f(held), heldLT)
		}
	}
}
