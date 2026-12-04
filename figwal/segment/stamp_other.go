//go:build !linux

package segment

import "os"

func stampOf(os.FileInfo) (fileStamp, bool) { return fileStamp{}, false }
