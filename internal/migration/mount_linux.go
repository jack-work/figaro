package migration

import (
	"errors"

	"golang.org/x/sys/unix"
)

// mountRoot asks statx, not st_dev: every btrfs subvolume has a device of
// its own and renames across it fine.
func mountRoot(dir string) (bool, error) {
	var st unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, dir, unix.AT_SYMLINK_NOFOLLOW, 0, &st)
	if errors.Is(err, unix.ENOSYS) {
		return devRoot(dir)
	}
	if err != nil {
		return false, err
	}
	if st.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return devRoot(dir)
	}
	return st.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
}
