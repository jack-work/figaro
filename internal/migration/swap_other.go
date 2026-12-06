//go:build !linux && !darwin

package migration

const nativeSwap = swapTwoRename

func exchange(a, b string) error { return errNoExchange }
