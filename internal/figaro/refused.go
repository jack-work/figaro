package figaro

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	refusedDir     = "refused"
	refusedPerAria = 20
	refusedFor     = 30 * 24 * time.Hour
)

func (s *Spool) KeepRefused(ariaID string, params json.RawMessage) (string, error) {
	if s == nil {
		return "", nil
	}
	root := filepath.Join(s.dir, refusedDir)
	dir := filepath.Join(root, ariaID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	now := time.Now()
	path := filepath.Join(dir, strconv.FormatInt(now.UnixNano(), 10)+".json")
	if err := os.WriteFile(path, params, 0o600); err != nil {
		return "", err
	}
	return path, dropOldRefused(root, dir, now)
}

func dropOldRefused(root, dir string, now time.Time) error {
	kept, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range kept[:max(len(kept)-refusedPerAria, 0)] {
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	arias, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, aria := range arias {
		if info, err := aria.Info(); err == nil && now.Sub(info.ModTime()) > refusedFor {
			if err := os.RemoveAll(filepath.Join(root, aria.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
