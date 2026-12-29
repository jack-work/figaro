package xwal

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/figwal/disk"
)

func TestARemovalIsOverOnTheDiskBeforeItsNameCanBeTakenAgain(t *testing.T) {
	dir := t.TempDir()
	s := bufferedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	gone := false
	stop := disk.ObserveDirSyncs(func(at string) {
		if at != dir {
			return
		}
		ents, err := os.ReadDir(dir)
		gone = err == nil && !slices.ContainsFunc(ents, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), removalPrefix) })
	})
	defer stop()
	if err := s.Remove(a, true); err != nil {
		t.Fatal(err)
	}
	if !gone {
		t.Fatal("the plan's own removal was not synced: a crash brings it back over a node born since")
	}
}
