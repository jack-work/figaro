package config

import (
	"strings"
	"testing"
)

func TestABoxOrWorkerNameIsOneFormPathSegment(t *testing.T) {
	for _, name := range []string{"a,b", "a.b", "a[0]", "a]"} {
		box := Config{Sandbox: SandboxConfig{Boxes: map[string]BoxConfig{name: {Exec: "/run/b/exec.sock"}}}}
		if err := box.validateSandbox(); err == nil || !strings.Contains(err.Error(), "a box name has no") {
			t.Errorf("box %q: %v", name, err)
		}
		if !nameHasSeparator(name) {
			t.Errorf("worker or pool %q was accepted", name)
		}
	}
	ok := Config{Sandbox: SandboxConfig{Boxes: map[string]BoxConfig{"judge-1_x": {Exec: "/run/b/exec.sock"}}}}
	if err := ok.validateSandbox(); err != nil {
		t.Errorf("canary: a plain box name was refused: %v", err)
	}
}
