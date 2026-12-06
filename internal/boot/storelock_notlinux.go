//go:build !linux

package boot

import "time"

func processStartedAfter(int, time.Time) bool { return false }
