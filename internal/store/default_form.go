package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jack-work/figaro/figwal/disk"
)

// DefaultFormRecord points at the unbound form `fig new` binds from, with what
// it was born from so the reload lifecycle can decide when a fresh one is due.
type DefaultFormRecord struct {
	FormID string `json:"form_id"`
	// BirthHash is compared against the outfit files only when Dirty: reload
	// sets the flag, the compute happens on the next `fig new`.
	BirthHash string `json:"birth_hash"`
	// BirthVersion: a live version past it means the form was patched by hand;
	// the next reload remints rather than propagating the patch to every aria.
	BirthVersion uint64 `json:"birth_version"`
	Dirty        bool   `json:"dirty,omitempty"`
	Minted       int64  `json:"minted,omitempty"`
	// BundledRoot is the upgrade trigger: a clean pointer is reused without any
	// comparison, so a binary upgrade replacing the shipped skills must be seen here.
	BundledRoot string `json:"bundled_root,omitempty"`
}

func (b *XwalBackend) defaultFormPath() string {
	return filepath.Join(b.root, "default_form.json")
}

// LoadDefaultForm reads the pointer; (nil, nil) when none exists yet.
func (b *XwalBackend) LoadDefaultForm() (*DefaultFormRecord, error) {
	data, err := os.ReadFile(b.defaultFormPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec DefaultFormRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (b *XwalBackend) SaveDefaultForm(rec *DefaultFormRecord) error {
	if b.closed.Load() {
		return ErrClosed
	}
	if rec.Minted == 0 {
		rec.Minted = time.Now().UnixNano()
	}
	prior, err := b.LoadDefaultForm()
	if err != nil {
		return err
	}
	if prior != nil && prior.FormID != rec.FormID {
		if err := b.recordDefaultForm(*prior); err != nil {
			return err
		}
	}
	if err := b.recordDefaultForm(*rec); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return b.replaceFile(b.defaultFormPath(), data)
}

const defaultFormRecordPrefix = "default_form.record."

func (b *XwalBackend) defaultFormRecordPath(id string) string {
	return filepath.Join(b.root, defaultFormRecordPrefix+id+".json")
}

func (b *XwalBackend) recordDefaultForm(rec DefaultFormRecord) error {
	path := b.defaultFormRecordPath(rec.FormID)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	rec.Dirty = false
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return b.replaceFile(path, data)
}

func (b *XwalBackend) replaceFile(path string, data []byte) error {
	f, err := os.CreateTemp(b.root, "default_form.*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o600); err != nil {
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
	return disk.SyncDir(b.root)
}

func (b *XwalBackend) supersededDefaultForms() ([]DefaultFormRecord, error) {
	entries, err := os.ReadDir(b.root)
	if err != nil {
		return nil, err
	}
	current, err := b.LoadDefaultForm()
	if err != nil || current == nil {
		return nil, err
	}
	var older []DefaultFormRecord
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, defaultFormRecordPrefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(b.root, name))
		if err != nil {
			continue
		}
		var rec DefaultFormRecord
		if json.Unmarshal(raw, &rec) != nil || rec.FormID == current.FormID || rec.Minted >= current.Minted {
			continue
		}
		older = append(older, rec)
	}
	return older, nil
}

func (b *XwalBackend) forgetDefaultForm(id string) error {
	if err := os.Remove(b.defaultFormRecordPath(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return disk.SyncDir(b.root)
}
