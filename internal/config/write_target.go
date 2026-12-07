package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var nixStore = "/nix/store/"

func WriteTarget(path string) (string, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && fi.Mode()&fs.ModeSymlink == 0 {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%s is a link that does not resolve: %w", path, err)
	}
	if strings.HasPrefix(target, nixStore) {
		return "", fmt.Errorf("%s is a link into the Nix store (%s); change it at its source", path, target)
	}
	tfi, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	if tfi.Mode().Perm()&0o200 == 0 || !dirWritable(filepath.Dir(target)) {
		return "", fmt.Errorf("%s is a link to %s, which is read-only; change it at its source", path, target)
	}
	return target, nil
}

func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".figaro-write-probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

func keepMode(path string, mode os.FileMode) os.FileMode {
	if fi, err := os.Stat(path); err == nil {
		return fi.Mode().Perm()
	}
	return mode
}
