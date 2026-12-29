package migration

import (
	"os"

	"golang.org/x/sys/unix"
)

func syncFileSystem(root string) error {
	d, err := os.Open(root)
	if err != nil {
		return err
	}
	defer d.Close()
	return unix.Syncfs(int(d.Fd()))
}
