//go:build windows

package auth

import (
	"fmt"
	"os"
)

func ownPrivateDir(path string, fi os.FileInfo) error {
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory of its own", path)
	}
	return nil
}
