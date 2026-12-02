package cli

import (
	"os"
	"strings"
)

func figaroKnob(k string) bool {
	return strings.HasPrefix(k, "FIGARO_") || strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "HUSH_")
}

func hostEnvWithoutKnobs() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !figaroKnob(k) {
			env = append(env, kv)
		}
	}
	return env
}
