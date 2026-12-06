//go:build !windows

package migration

import (
	"path/filepath"
	"syscall"
)

func devRoot(dir string) (bool, error) {
	var sa, sb syscall.Stat_t
	if err := syscall.Stat(dir, &sa); err != nil {
		return false, err
	}
	if err := syscall.Stat(filepath.Dir(dir), &sb); err != nil {
		return false, err
	}
	return sa.Dev != sb.Dev, nil
}
