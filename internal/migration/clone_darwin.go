package migration

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

var errNoClone = errors.New("no clone here")

func cloneFile(out, in *os.File) error { return errNoClone }

func isSubvolume(dir string) bool { return false }

func snapshot(src, dst string) error { return errNoClone }

func destroySubvolume(dir string) error { return errNoClone }

// cloneTree is clonefile(2) of a whole directory, copy-on-write on APFS.
func cloneTree(src, dst string) error {
	err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EXDEV) {
		return errNoClone
	}
	return err
}
