package progress

import "sync/atomic"

var (
	count atomic.Int64
	stage atomic.Pointer[string]
)

func Bump(n int64) { count.Add(n) }

func Enter(name string) { stage.Store(&name) }

func Sample() (string, int64) {
	name := ""
	if p := stage.Load(); p != nil {
		name = *p
	}
	return name, count.Load()
}
