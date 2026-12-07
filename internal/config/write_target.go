package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var nixStore = "/nix/store/"

var foldsCase = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

func (l *Loaded) ResolveOutsideBases(path string) (string, error) {
	target, err := ResolveOutfitRoot(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if withinDir(target, strings.TrimSuffix(nixStore, string(filepath.Separator)), foldsCase) {
		return "", fmt.Errorf("%s resolves into the Nix store (%s); change it at its source", path, target)
	}
	if l != nil {
		for _, b := range l.Bases {
			rb, err := ResolveOutfitRoot(b)
			if err != nil {
				return "", err
			}
			if withinDir(target, rb, foldsCase) {
				return "", fmt.Errorf("%s resolves to %s, inside the config base %s; change it at its source", path, target, b)
			}
		}
	}
	return target, nil
}

func (l *Loaded) WriteTarget(path string) (string, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		if _, err := os.Stat(path); err != nil {
			return "", fmt.Errorf("%s is a link that does not resolve; fix or remove it", path)
		}
	}
	target, err := l.ResolveOutsideBases(path)
	if err != nil {
		return "", err
	}
	tfi, err := os.Stat(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err == nil && tfi.Mode().Perm()&0o200 == 0 {
		return "", fmt.Errorf("%s is read-only; change its mode or change it at its source", target)
	}
	if dir := filepath.Dir(target); dirExists(dir) && !dirWritable(dir) {
		return "", fmt.Errorf("%s is in %s, which is read-only; change it at its source", path, dir)
	}
	return target, nil
}

func dirExists(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && fi.IsDir()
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

func withinDir(target, dir string, fold bool) bool {
	if fold {
		target, dir = strings.ToLower(target), strings.ToLower(dir)
	}
	return target == dir || strings.HasPrefix(target, dir+string(filepath.Separator))
}
