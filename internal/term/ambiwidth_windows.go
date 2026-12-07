//go:build windows

package term

import "time"

func ProbeAmbiguousWide(time.Duration) (wide, ok bool) { return false, false }

func MeasureDrawn(string, time.Duration) (int, bool) { return 0, false }
