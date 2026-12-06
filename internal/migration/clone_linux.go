package migration

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/unix"
)

var errNoClone = errors.New("no reflink here")

func cloneFile(out, in *os.File) error {
	err := unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.EXDEV), errors.Is(err, unix.EINVAL),
		errors.Is(err, unix.ENOTTY), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EPERM):
		return errNoClone
	}
	return err
}

const (
	btrfsIoctlMagic = 0x94
	btrfsNameMax    = 4087
)

type btrfsVolArgs struct {
	fd   int64
	name [btrfsNameMax + 1]byte
}

func btrfsIOW(nr uintptr) uintptr {
	return 1<<30 | unsafe.Sizeof(btrfsVolArgs{})<<16 | btrfsIoctlMagic<<8 | nr
}

var (
	btrfsSnapCreate   = btrfsIOW(1)
	btrfsSubvolCreate = btrfsIOW(14)
	btrfsSnapDestroy  = btrfsIOW(15)
)

func isSubvolume(dir string) bool {
	var fs unix.Statfs_t
	if unix.Statfs(dir, &fs) != nil || uint32(fs.Type) != unix.BTRFS_SUPER_MAGIC {
		return false
	}
	var st unix.Stat_t
	return unix.Stat(dir, &st) == nil && st.Ino == 256
}

func volIoctl(parent string, req uintptr, name string, fd int) error {
	if len(name) > btrfsNameMax {
		return unix.ENAMETOOLONG
	}
	p, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer p.Close()
	args := btrfsVolArgs{fd: int64(fd)}
	copy(args.name[:], name)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, p.Fd(), req, uintptr(unsafe.Pointer(&args)))
	if errno != 0 {
		return errno
	}
	return nil
}

func snapshot(src, dst string) error {
	s, err := os.Open(src)
	if err != nil {
		return err
	}
	defer s.Close()
	return volIoctl(filepath.Dir(dst), btrfsSnapCreate, filepath.Base(dst), int(s.Fd()))
}

func destroySubvolume(dir string) error {
	if !isSubvolume(dir) {
		return errNoClone
	}
	return volIoctl(filepath.Dir(dir), btrfsSnapDestroy, filepath.Base(dir), 0)
}

func cloneTree(src, dst string) error { return errNoClone }
