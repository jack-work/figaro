// Package migration runs a store's one-way steps on a copy and swaps the
// copy in under an intent record, so a failure at any point leaves the store
// as the previous build wrote it.
package migration

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	liveName    = "arias"
	nextName    = "arias.next"
	swapName    = "arias.swap"
	prevName    = "arias.prev"
	dropPrefix  = "arias.drop."
	recordName  = "migration.json"
	refusedName = "refused.json"
	retiredName = ".retired-at"
	idName      = ".migration-id"
)

type dirs struct{ state string }

func (d dirs) live() string    { return filepath.Join(d.state, liveName) }
func (d dirs) next() string    { return filepath.Join(d.state, nextName) }
func (d dirs) swap() string    { return filepath.Join(d.state, swapName) }
func (d dirs) prev() string    { return filepath.Join(d.state, prevName) }
func (d dirs) record() string  { return filepath.Join(d.state, recordName) }
func (d dirs) refused() string { return filepath.Join(d.state, refusedName) }

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func idOf(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, idName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}

// writeDurable is tmp, fsync, rename, fsync of the parent.
func writeDurable(path string, body []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

func removeDurable(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(path))
}
