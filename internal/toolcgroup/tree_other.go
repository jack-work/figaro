//go:build !linux

package toolcgroup

import "errors"

var errUnsupported = errors.New("toolcgroup: tool cgroups need Linux")

type Tree struct{}

func Own(*Registry, Limits) *Tree { return &Tree{} }

func (t *Tree) Root() (string, error) { return "", errUnsupported }

func (t *Tree) Prefix() (string, error) { return "", errUnsupported }

func (t *Tree) FD(string) (int, error) { return -1, errUnsupported }

func (t *Tree) Kill(string) error { return errUnsupported }

func (t *Tree) Release(string) error { return errUnsupported }

func Delegated() bool { return false }

func ProcCgroupOf(int) (string, error) { return "", errUnsupported }
