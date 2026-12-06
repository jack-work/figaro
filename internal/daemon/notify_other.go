//go:build !linux

package daemon

func lockWaitStatus() func(string) { return nil }
