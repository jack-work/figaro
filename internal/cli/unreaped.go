package cli

import "strings"

func unreapedWarning(boxes []string) string {
	return "sessions may still run in box " + strings.Join(boxes, ", ") + ", which this aria left; the daemon retries ending them at each turn and on kill"
}

func unreapedNote(boxes []string) string {
	if len(boxes) == 0 {
		return ""
	}
	return "! sessions left in " + strings.Join(boxes, ",")
}
