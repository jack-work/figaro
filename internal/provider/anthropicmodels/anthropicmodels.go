package anthropicmodels

import (
	"strconv"
	"strings"
)

func normalize(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return strings.ReplaceAll(m, ".", "-")
}

const ClaudeCodeVersion = "2.1.322"

var versionFloors = map[string]string{
	"claude-fable-5-1": "2.1.251",
	"claude-opus-5-5":  "2.1.280",
}

func VersionFloor(model string) string {
	m := normalize(model)
	best, floor := 0, ""
	for prefix, v := range versionFloors {
		if len(prefix) <= best || !strings.HasPrefix(m, prefix) {
			continue
		}
		if len(m) > len(prefix) && m[len(prefix)] != '-' {
			continue
		}
		best, floor = len(prefix), v
	}
	return floor
}

func CompareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
