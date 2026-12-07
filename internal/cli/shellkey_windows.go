//go:build windows

package cli

import "os"

func shellKey() int { return os.Getppid() }
