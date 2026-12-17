package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/jack-work/figaro/api/form"
)

type PresentStore interface {
	Load() (form.Snapshot, uint64, error)
	Stage(form.Snapshot, uint64) error
	Commit(uint64) error
}

type presentKeeper interface {
	PresentStore() PresentStore
}

type presentFile struct {
	path   string
	staged uint64
}

type presentRecord struct {
	Version uint64          `json:"version"`
	Present json.RawMessage `json:"present"`
}

func (p *presentFile) tmp() string { return p.path + ".tmp" }

func (p *presentFile) Load() (form.Snapshot, uint64, error) {
	raw, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return form.Snapshot{}, 0, nil
	}
	if err != nil {
		return form.Snapshot{}, 0, err
	}
	var rec presentRecord
	var snap form.Snapshot
	err = json.Unmarshal(raw, &rec)
	if err == nil && len(rec.Present) > 0 {
		err = json.Unmarshal(rec.Present, &snap)
	}
	if err != nil {
		slog.Warn("form present state unreadable: kept as unreadable until rebuilt", "path", p.path, "err", err)
		why, _ := json.Marshal(err.Error())
		return form.Snapshot{}.SetPath(presentUnreadableKey, why), 0, nil
	}
	return snap, rec.Version, nil
}

func (p *presentFile) Stage(snap form.Snapshot, version uint64) error {
	p.staged = 0
	present, err := snap.MarshalJSON()
	if err != nil {
		return err
	}
	body, err := json.Marshal(presentRecord{Version: version, Present: present})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p.tmp(), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	p.staged = version
	return nil
}

func (p *presentFile) Commit(version uint64) error {
	if p.staged != version {
		return fmt.Errorf("%s: version %d committed, %d staged", p.path, version, p.staged)
	}
	p.staged = 0
	if err := os.Rename(p.tmp(), p.path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(p.path))
}

func (b *XwalBackend) presentPath(id string) string {
	return filepath.Join(studyIndexRoot(b.root), strings.TrimPrefix(id, "@")+".json")
}

func (l *compactingStumpLog) PresentStore() PresentStore {
	return &presentFile{path: filepath.Join(studyIndexRoot(l.store.root), strings.TrimPrefix(l.stump, "@")+".json")}
}

func (l *xwalFormLog) PresentStore() PresentStore {
	return &presentFile{path: l.backend.presentPath(l.ariaID)}
}
