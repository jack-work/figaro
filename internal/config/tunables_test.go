package config

import (
	"strings"
	"testing"
)

func TestStoreSegmentSizeDefault(t *testing.T) {
	l, err := loadWith(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := l.SegmentSize(); got != defaultSegmentSize {
		t.Errorf("SegmentSize = %d, want %d", got, defaultSegmentSize)
	}
	var noConfig *Loaded // nil-safe: a store opened without config, same policy
	if got := noConfig.SegmentSize(); got != defaultSegmentSize {
		t.Errorf("nil SegmentSize = %d, want %d", got, defaultSegmentSize)
	}
}

func TestStoreSegmentSizeExplicit(t *testing.T) {
	l, err := loadWith(t, "[store]\nsegment_size = 8388608\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := l.SegmentSize(); got != 8388608 {
		t.Errorf("SegmentSize = %d, want 8388608", got)
	}
}

func TestStoreSegmentSizeFloor(t *testing.T) {
	for _, tomlText := range []string{"[store]\nsegment_size = 4096\n", "[store]\nsegment_size = 0\n"} {
		_, err := loadWith(t, tomlText)
		if err == nil {
			t.Fatalf("%q: expected a validation error, got nil", tomlText)
		}
		if !strings.Contains(err.Error(), "must be >= 1048576") {
			t.Errorf("%q: error does not name the floor: %v", tomlText, err)
		}
	}
}

func TestStreamEmitInterval(t *testing.T) {
	l, err := loadWith(t, "")
	if err != nil {
		t.Fatal(err)
	}
	var noConfig *Loaded
	if l.StreamEmitIntervalMs() != 90 || noConfig.StreamEmitIntervalMs() != 90 {
		t.Errorf("default emit interval = %d/%d, want 90", l.StreamEmitIntervalMs(), noConfig.StreamEmitIntervalMs())
	}
	if l, err := loadWith(t, "[cli]\nstream_emit_interval_ms = 0\n"); err != nil || l.StreamEmitIntervalMs() != 0 {
		t.Errorf("explicit 0: got %v, %v", l, err)
	}
	if _, err := loadWith(t, "[cli]\nstream_emit_interval_ms = -1\n"); err == nil {
		t.Error("negative interval: expected a validation error, got nil")
	}
}

// The node sweep ships dry: a store's first boot only reports.
func TestFormMergeIsOffUnlessAsked(t *testing.T) {
	for body, want := range map[string]Retention{
		"":                               RetentionOff,
		"[store]\nmerge = \"on\"\n":      RetentionOn,
		"[store]\nmerge = \"dry-run\"\n": RetentionDryRun,
		"[store]\nmerge = \"yes\"\n":     RetentionOff,
	} {
		l, err := loadWith(t, body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := l.FormMerge()
		if got != want || (err != nil) != strings.Contains(body, "yes") {
			t.Errorf("%q: FormMerge = %q, %v; want %q", body, got, err, want)
		}
	}
}

func TestNodeSweepDefaultsToDryRun(t *testing.T) {
	for body, want := range map[string]Retention{
		"":                                RetentionDryRun,
		"[store]\nnode_sweep = \"on\"\n":  RetentionOn,
		"[store]\nnode_sweep = \"off\"\n": RetentionOff,
	} {
		l, err := loadWith(t, body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := l.NodeSweep()
		if err != nil || got != want {
			t.Errorf("%q: NodeSweep = %q, %v; want %q", body, got, err, want)
		}
	}
	l, err := loadWith(t, "[store]\nnode_sweep = \"yes\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.NodeSweep(); err == nil {
		t.Error("node_sweep = \"yes\" was accepted")
	}
}

// Form history is kept by default: every fork point stays reachable until
// gc is turned on for the store.
func TestStoreGCDefaultsToOff(t *testing.T) {
	for body, want := range map[string]Retention{
		"":                            RetentionOff,
		"[store]\ngc = \"dry-run\"\n": RetentionDryRun,
		"[store]\ngc = \"on\"\n":      RetentionOn,
		"[store]\ngc = \"off\"\n":     RetentionOff,
	} {
		l, err := loadWith(t, body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := l.Retention()
		if err != nil || got != want {
			t.Errorf("%q: Retention = %q, %v; want %q", body, got, err, want)
		}
	}
}
