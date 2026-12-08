//go:build linux

package toolcgroup

import (
	"path/filepath"
	"testing"
)

func TestANameThatIsNotOneAriaReachesNoCgroup(t *testing.T) {
	mount, u := fakeUnit(t, "cpu io memory pids")
	tree := kernelLike(t, At(mount, "/u", NewRegistry(), sample), mount)
	if _, err := tree.Root(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"/", "a/b", "../u", "a\x00b", "", ".", ".."} {
		if err := tree.Kill(name); err == nil {
			t.Errorf("Kill(%q) was taken as an aria id", name)
		}
		if _, err := tree.FD(name); err == nil {
			t.Errorf("FD(%q) was taken as an aria id", name)
		}
		if err := tree.Release(name); err == nil {
			t.Errorf("Release(%q) was taken as an aria id", name)
		}
	}
	absent(t, filepath.Join(u, "tools", "cgroup.kill"))
	absent(t, filepath.Join(u, "cgroup.kill"))
}
