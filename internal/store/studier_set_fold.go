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

func (b *XwalBackend) foldStudierSetsAtOpen() error {
	root := studyIndexRoot(b.root)
	ents, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("fold studier sets: %w", err)
	}
	for _, ent := range ents {
		if !ent.IsDir() {
			continue
		}
		if err := b.foldStudierDir(ent.Name()); err != nil {
			return fmt.Errorf("fold studier sets: %s: %w", ent.Name(), err)
		}
	}
	return nil
}

func (b *XwalBackend) reconcileFoldedStudierSetsAtOpen() error {
	if b.studiersFolded {
		if audit := b.ReconcileStudyIndex(); audit.Added > 0 || audit.Removed > 0 {
			slog.Info("study index reconciled after the fold", "sources", audit.Sources, "added", audit.Added, "removed", audit.Removed)
		}
	}
	return nil
}

func (b *XwalBackend) foldStudierDir(source string) error {
	dir := filepath.Join(studyIndexRoot(b.root), source)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	set := map[string]json.RawMessage{}
	var folded []string
	for _, ent := range ents {
		name := ent.Name()
		path := filepath.Join(dir, name)
		if strings.HasSuffix(name, ".tmp") {
			folded = append(folded, path)
			continue
		}
		studier, ok := strings.CutSuffix(name, ".json")
		if !ok {
			continue
		}
		folded = append(folded, path)
		raw, err := os.ReadFile(path)
		var e StudyEntry
		if err == nil {
			err = json.Unmarshal(raw, &e)
		}
		if err == nil {
			raw, err = json.Marshal(e)
		}
		if err != nil {
			raw, _ = json.Marshal(StudyEntry{From: 0, Dropped: true})
		}
		set[studierKey(studier)] = raw
	}
	if len(folded) == 0 {
		return nil
	}
	b.studiersFolded = true
	file := &presentFile{path: b.presentPath(source)}
	present, version, err := file.Load()
	if err != nil {
		return err
	}
	keep := map[string]json.RawMessage{}
	for k, raw := range set {
		if _, held := present.Get(k); !held {
			keep[k] = raw
		}
	}
	if len(keep) > 0 {
		next := present.Apply(form.Build(present, keep, nil))
		if err := file.Stage(next, version+1); err != nil {
			return err
		}
		if err := file.Commit(version + 1); err != nil {
			return err
		}
	}
	for _, path := range folded {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := os.Remove(dir); err == nil {
		return syncDir(filepath.Dir(dir))
	}
	return nil
}
