//go:build !linux

package cli

func readDaemonConfigEnv() (map[string]string, bool) { return nil, false }
