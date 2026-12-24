//go:build !linux

package local

func toolArgv(command string) []string { return []string{bashPath(), "-c", command} }
