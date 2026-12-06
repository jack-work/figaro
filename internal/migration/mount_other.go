//go:build !linux && !windows

package migration

func mountRoot(dir string) (bool, error) { return devRoot(dir) }
