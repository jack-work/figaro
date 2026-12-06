package form

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const (
	HistoryShort   = "short"
	HistoryFull    = "full"
	HistoryStudied = "studied"
	historyLast    = "last:"
)

type History struct {
	Short, Full, Studied bool
	Last                 uint64
}

func ParseHistory(v string) (History, error) {
	switch v {
	case "":
		return History{}, nil
	case HistoryShort:
		return History{Short: true}, nil
	case HistoryFull:
		return History{Full: true}, nil
	case HistoryStudied:
		return History{Studied: true}, nil
	}
	if n, ok := strings.CutPrefix(v, historyLast); ok {
		if last, err := strconv.ParseUint(n, 10, 64); err == nil && last > 0 {
			return History{Last: last}, nil
		}
	}
	return History{}, fmt.Errorf("history %q: want short, full, studied or last:N", v)
}

func ShapeHistory() Shape {
	return Shape{Name: "short | full | studied | last:N", check: func(raw json.RawMessage) error {
		s, ok := asString(raw)
		if !ok || s == "" {
			return want("short, full, studied or last:N", raw)
		}
		if _, err := ParseHistory(s); err != nil {
			return want("short, full, studied or last:N", raw)
		}
		return nil
	}}
}
