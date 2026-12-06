package daemon

import (
	"testing"

	"github.com/jack-work/figaro/internal/progress"
)

// systemd extends a start only while its progress counter moves, so a copy
// migration that reported only to the log would be killed 60 s in.
func TestAMigrationMovesTheStartsProgress(t *testing.T) {
	report := startProgress()
	_, before := progress.Sample()
	report("copying", 3)
	report("copying", 4)
	stage, after := progress.Sample()
	if after-before != 7 {
		t.Fatalf("progress moved by %d, want 7", after-before)
	}
	if stage != "migrating the store: copying" {
		t.Fatalf("the start reports stage %q", stage)
	}
}
