//go:build !linux

package migration

import "errors"

func syncFileSystem(string) error { return errors.ErrUnsupported }
