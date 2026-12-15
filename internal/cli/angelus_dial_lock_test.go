package cli

import (
	"net"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/config"
)

// A dial over wss can take its whole 15 s timeout against an endpoint that
// accepts and never answers. The render lock must stay free meanwhile, or
// the pager stops painting for as long.
func TestTheLazyDialDoesNotHoldTheRenderLock(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- c
		}
	}()

	t.Setenv("FIGARO_TROUPE", "blackhole-"+t.Name())
	k := endpointKey{"blackhole-" + t.Name(), config.DefaultConfigDir(), boot.AngelusRuntimeDir()}
	endpointMu.Lock()
	if endpointCached == nil {
		endpointCached = map[endpointKey]endpoint{}
	}
	endpointCached[k] = endpoint{ep: transport.Endpoint{Scheme: "wss", Address: "wss://" + ln.Addr().String()}, configured: true}
	endpointMu.Unlock()
	t.Cleanup(func() {
		endpointMu.Lock()
		delete(endpointCached, k)
		endpointMu.Unlock()
	})

	in := &interactiveInput{mu: new(renderLock), loaded: &config.Loaded{}}
	dialed := make(chan error, 1)
	go func() {
		_, err := in.angelus()
		dialed <- err
	}()

	var conn net.Conn
	select {
	case conn = <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the dial never reached the endpoint")
	}
	locked := make(chan struct{})
	go func() {
		in.mu.Lock()
		in.mu.Unlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(time.Second):
		conn.Close()
		<-dialed
		t.Fatal("the render lock was held for the whole dial")
	}
	conn.Close()
	if err := <-dialed; err == nil {
		t.Fatal("dialed an endpoint that never answered")
	}
}
