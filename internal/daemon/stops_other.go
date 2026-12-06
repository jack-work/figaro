//go:build !unix

package daemon

import "os"

func dieBy(os.Signal) {
	os.Exit(1)
}
