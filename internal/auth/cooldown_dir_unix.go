//go:build !windows

package auth

import (
	"fmt"
	"os"
	"syscall"
)

func ownPrivateDir(path string, fi os.FileInfo) error {
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory of its own", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to uid %d, not %d", path, st.Uid, os.Getuid())
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o, which lets others in", path, fi.Mode().Perm())
	}
	return nil
}
