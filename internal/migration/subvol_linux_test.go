package migration

import (
	"testing"
)

func createSubvolume(parent, name string) error {
	return volIoctl(parent, btrfsSubvolCreate, name, 0)
}

func TestASubvolumeStoreIsMigratedBySnapshot(t *testing.T) {
	state := t.TempDir()
	if err := createSubvolume(state, liveName); err != nil {
		t.Skipf("no unprivileged btrfs subvolume here: %v", err)
	}
	pendingStore(t, state)
	res := prepare(t, options(state))
	if res.Record == nil || res.Record.Method != methodSnapshot {
		t.Fatalf("method %+v, want snapshot", res.Record)
	}
	requireMigrated(t, state)
	d := dirs{state}
	if !isSubvolume(d.live()) || !isSubvolume(d.prev()) {
		t.Fatalf("after the swap arias subvolume=%v, arias.prev subvolume=%v", isSubvolume(d.live()), isSubvolume(d.prev()))
	}
}
