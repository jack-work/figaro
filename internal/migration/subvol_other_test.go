//go:build !linux

package migration

func createSubvolume(parent, name string) error { return errNoClone }
