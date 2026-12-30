package angelus

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var errFrameNames = errors.New("endpoint frame names a member twice or in another case")

var envelopeMembers = []string{"jsonrpc", "id", "method", "params", "result", "error"}

const longestMemberName = 64

type memberNames struct {
	object  bool
	next    bool
	reading bool
	seen    []string
	name    []byte
	refused error
}

func (m *memberNames) text(b []byte) {
	if m.reading {
		m.name = append(m.name, b[:min(len(b), longestMemberName-len(m.name))]...)
	}
}

func (m *memberNames) at(c byte, depth int, inString, escaped bool) bool {
	switch {
	case inString && m.reading && (escaped || c != '"'):
		m.text([]byte{c})
	case inString && m.reading:
		return m.end()
	case inString || depth > 1:
	case depth == 0 && (c == '{' || c == '['):
		m.object, m.next, m.seen = c == '{', true, m.seen[:0]
	case c == ',':
		m.next = true
	case c == ':':
		m.next = false
	case c == '"' && depth == 1 && m.object && m.next:
		m.reading, m.name = true, append(m.name[:0], '"')
	}
	return false
}

func (m *memberNames) end() bool {
	m.reading = false
	var name string
	if len(m.name) >= longestMemberName || json.Unmarshal(append(m.name, '"'), &name) != nil {
		return false
	}
	is := slices.IndexFunc(envelopeMembers, func(known string) bool { return strings.EqualFold(known, name) })
	if is < 0 {
		return false
	}
	if name != envelopeMembers[is] || slices.Contains(m.seen, name) {
		m.refused = fmt.Errorf("%w: %q", errFrameNames, name)
		return true
	}
	m.seen = append(m.seen, name)
	return false
}
