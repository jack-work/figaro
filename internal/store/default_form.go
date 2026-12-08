package store

import (
	"encoding/json"
	"os"
	"path/filepath"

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
	b.defaultFormsMu.Lock()
	defer b.defaultFormsMu.Unlock()
	if b.closed.Load() {
		return ErrClosed
	}
	prior, err := b.LoadDefaultForm()
	if err != nil {
		return err
	}
	if prior != nil && prior.FormID != rec.FormID {
		ids, err := b.supersededDefaultForms()
		if err != nil {
			return err
		}
		if !hasDefaultForm(ids, prior.FormID) {
			if err := b.saveSupersededDefaultForms(append(ids, *prior)); err != nil {
				return err
			}
		}
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := b.defaultFormPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, b.defaultFormPath()); err != nil {
		return err
	}
	return disk.SyncDir(b.root)
}

func (b *XwalBackend) supersededDefaultFormsPath() string {
	return filepath.Join(b.root, "superseded_default_forms.json")
}

func (b *XwalBackend) supersededDefaultForms() ([]DefaultFormRecord, error) {
	raw, err := os.ReadFile(b.supersededDefaultFormsPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []DefaultFormRecord
	err = json.Unmarshal(raw, &ids)
	return ids, err
}

func (b *XwalBackend) saveSupersededDefaultForms(ids []DefaultFormRecord) error {
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	path := b.supersededDefaultFormsPath()
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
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
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return disk.SyncDir(b.root)
}

func hasDefaultForm(records []DefaultFormRecord, id string) bool {
	for _, rec := range records {
		if rec.FormID == id {
			return true
		}
	}
	return false
}
