package angelus_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/store"
)

// Work that must wait for READY (the arias.prev prune) waits on Ready; it
// must not close before the CLI endpoint is bound. Ten starts, since a Ready
// closed early still races the bind.
func TestReadyClosesOnceTheCLIEndpointIsBound(t *testing.T) {
	for range 10 {
		a := angelus.New(angelus.Config{Backend: store.NewTestBackend(t), RuntimeDir: testRuntimeDir(t, t.TempDir())})
		select {
		case <-a.Ready():
			t.Fatal("ready before Run")
		default:
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- a.Run(ctx) }()
		select {
		case <-a.Ready():
		case <-time.After(10 * time.Second):
			t.Fatal("never ready")
		}
		c, err := net.Dial("unix", a.SocketPath)
		if err != nil {
			t.Fatalf("ready, but the CLI endpoint does not answer: %v", err)
		}
		c.Close()
		cancel()
		<-done
	}
}
