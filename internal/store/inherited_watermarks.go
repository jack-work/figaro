package store

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/jack-work/figaro/internal/progress"
)

func (b *XwalBackend) inheritForkWatermarksAtOpen() error {
	f, err := readSchema(b.root)
	if err != nil {
		return err
	}
	if f.Inherited {
		return nil
	}
	progress.Enter("opening the store: fork watermarks")
	start := time.Now()
	r, err := b.store.trunks.InheritForkWatermarks(chanForm, func(node string, err error) error {
		return passOver("inherited watermarks", node, err)
	})
	if err != nil {
		return fmt.Errorf("store %s: inherited watermarks: %w", b.root, err)
	}
	if f, err = readSchema(b.root); err != nil {
		return err
	}
	f.Inherited = true
	if err := writeSchema(b.root, f); err != nil {
		return err
	}
	slog.Info("fork watermarks now name their parent's state", "root", b.root,
		"forks", r.Converted, "bytes_saved", r.Saved, "ms", time.Since(start).Milliseconds())
	return nil
}
