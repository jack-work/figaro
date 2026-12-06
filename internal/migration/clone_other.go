//go:build !linux && !darwin

package migration

import (
	"errors"
	"os"
)

var errNoClone = errors.New("no clone here")

func cloneFile(out, in *os.File) error { return errNoClone }

func isSubvolume(dir string) bool { return false }

func snapshot(src, dst string) error { return errNoClone }

func destroySubvolume(dir string) error { return errNoClone }

func cloneTree(src, dst string) error { return errNoClone }
