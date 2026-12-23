package provider

import "github.com/jack-work/figaro/api/message"

const HandsFreeStyle = "For this spoken message: Answer the latest spoken request first in one or two short sentences. If work will take time, say what you’re checking, then do it. Delegate independent slow parts when useful. Accept corrections immediately. Give one short progress update only when it helps. Don’t read code, links or tool output aloud unless asked. Distinguish started from finished."

func HandsFreeLabel(c message.Content) string {
	if !c.HandsFree || c.Text == "" || !speaker(c) {
		return ""
	}
	return Reminder("hands-free", "spoken")
}

func HandsFreeGuidance(m message.Message) string {
	for i := len(m.Content) - 1; i >= 0; i-- {
		c := m.Content[i]
		if c.Type != message.ContentProse || c.Text == "" || !speaker(c) {
			continue
		}
		if !c.HandsFree {
			return ""
		}
		return Reminder("hands-free-reply", HandsFreeStyle)
	}
	return ""
}

func speaker(c message.Content) bool {
	if c.Delivery != "" || c.Sender == message.ResumeSender || c.Sender == message.SuccessionSender {
		return false
	}
	return !FigaroSender(c.Sender)
}
