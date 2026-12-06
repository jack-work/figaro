package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const MigrationIDName = ".migration-id"

var ErrMidMigration = errors.New("a migration by a newer figaro has not committed")

func refuseMidMigration(root string) error {
	_, err := os.Stat(filepath.Join(root, MigrationIDName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("store %s carries %s: %w; start the newest figaro to finish or undo it, then try again",
		root, MigrationIDName, ErrMidMigration)
}
