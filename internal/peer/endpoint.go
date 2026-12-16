package peer

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

type Verify func(ctx context.Context, bearer string) (context.Context, error)

type Delegate func(ctx context.Context, user string) (context.Context, error)

type Endpoint struct {
	Members   Membership
	Versions  *Versions
	Verify    Verify
	Delegate  Delegate
	Handshake time.Duration

	mu   sync.Mutex
	open map[string]map[*context.CancelFunc]struct{}
}

const evictGrace = time.Second

func (d *Endpoint) Evict(node string) {
	d.mu.Lock()
	conns := d.open[node]
	delete(d.open, node)
	d.mu.Unlock()
	if len(conns) == 0 {
		return
	}
	time.AfterFunc(evictGrace, func() {
		for cancel := range conns {
			(*cancel)()
		}
	})
}

func (d *Endpoint) track(ctx context.Context, node string) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	key := &cancel
	d.mu.Lock()
	if d.open == nil {
		d.open = map[string]map[*context.CancelFunc]struct{}{}
	}
	if d.open[node] == nil {
		d.open[node] = map[*context.CancelFunc]struct{}{}
	}
	d.open[node][key] = struct{}{}
	d.mu.Unlock()
	context.AfterFunc(ctx, func() {
		d.mu.Lock()
		delete(d.open[node], key)
		if len(d.open[node]) == 0 {
			delete(d.open, node)
		}
		d.mu.Unlock()
	})
	return ctx
}

const defaultHandshake = 10 * time.Second

type viaKey struct{}

func Via(ctx context.Context) (string, bool) {
	node, ok := ctx.Value(viaKey{}).(string)
	return node, ok
}

func (d *Endpoint) Admit(ctx context.Context, conn net.Conn) (context.Context, error) {
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return nil, fmt.Errorf("node endpoint: %s did not arrive over TLS", conn.RemoteAddr())
	}
	wait := d.Handshake
	if wait <= 0 {
		wait = defaultHandshake
	}
	deadline := time.Now().Add(wait)
	if err := tc.SetDeadline(deadline); err != nil {
		return nil, err
	}
	hctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		return nil, fmt.Errorf("node endpoint: handshake with %s: %w", conn.RemoteAddr(), err)
	}
	ctx, err := d.enter(ctx, tc)
	if aerr := answer(tc, d.Members, err); aerr != nil && err == nil {
		err = aerr
	}
	if err != nil {
		return nil, fmt.Errorf("node endpoint: %s: %w", conn.RemoteAddr(), err)
	}
	node, _ := Via(ctx)
	return d.track(ctx, node), tc.SetDeadline(time.Time{})
}

type leftAlready struct{ node string }

func IsLeftAlready(err error) bool {
	left := (*leftAlready)(nil)
	return errors.As(err, &left)
}

func (e *leftAlready) Error() string {
	return fmt.Sprintf("node %s left the troupe, and this node holds its leave", e.node)
}

func (d *Endpoint) enter(ctx context.Context, tc *tls.Conn) (context.Context, error) {
	cert := tc.ConnectionState().PeerCertificates[0]
	node, ok := d.Members.NodeOf(cert)
	var p rpc.Passage
	if !ok {
		left, gone := d.Members.Left(cert)
		if !gone {
			return nil, errors.New("the certificate names no peer of this node")
		}
		if err := readLine(tc, &p); err != nil {
			return nil, fmt.Errorf("node %s: passage: %w", left, err)
		}
		return nil, &leftAlready{node: left}
	}
	if err := readLine(tc, &p); err != nil {
		return nil, fmt.Errorf("node %s: passage: %w", node, err)
	}
	if err := rpc.PassageProtocolError(node, p.Protocol); err != nil {
		return nil, err
	}
	d.Versions.Saw(node, p.Version, d.Members.Version(), p.Policy)
	d.Versions.Presented(node, cert)
	ctx = rpc.WithPeerProtocol(ctx, rpc.PeerProtocol(p.Protocol))
	ctx = authz.WithPrincipal(ctx, rpc.Principal{Kind: rpc.PrincipalNode, ID: node})
	ctx = context.WithValue(ctx, viaKey{}, node)
	bearer := p.Bearer
	if p.OnBehalf != nil {
		if p.Bearer != "" {
			return nil, fmt.Errorf("node %s sent a bearer and an on-behalf-of caller at once", node)
		}
		bearer = p.OnBehalf.Bearer
	}
	switch {
	case p.Forwarded && bearer == "":
		return nil, fmt.Errorf("node %s forwarded a caller without its bearer", node)
	case !p.Forwarded && (p.Bearer != "" || p.OnBehalf != nil):
		return nil, fmt.Errorf("node %s sent a bearer for no forwarded caller", node)
	case !p.Forwarded:
		return ctx, nil
	case d.Verify == nil:
		return nil, errors.New("this node cannot verify a forwarded caller")
	case p.OnBehalf != nil && d.Delegate == nil:
		return nil, errors.New("this node takes no forwarded caller acting on behalf of a user")
	}
	ctx, err := d.Verify(ctx, bearer)
	if err == nil && p.OnBehalf != nil {
		ctx, err = d.Delegate(ctx, p.OnBehalf.User)
	}
	if err != nil {
		slog.Warn("node endpoint: forwarded caller refused", "node", node, "err", err)
		return nil, fmt.Errorf("forwarded caller: %w", err)
	}
	return ctx, nil
}

func answer(w io.Writer, m Membership, refused error) error {
	if left := (*leftAlready)(nil); errors.As(refused, &left) {
		return writeLine(w, rpc.PassageAnswer{Error: left.Error(), Left: true})
	}
	a := rpc.PassageAnswer{Version: m.Version(), Policy: m.PolicyVersion(), Protocol: rpc.ProtocolVersion}
	if refused != nil {
		a.Error = refused.Error()
	}
	return writeLine(w, a)
}

func writeLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

func readLine(r io.Reader, v any) error {
	buf := make([]byte, 0, 256)
	one := make([]byte, 1)
	for len(buf) < rpc.MaxPassage {
		if _, err := io.ReadFull(r, one); err != nil {
			return err
		}
		if one[0] == '\n' {
			return json.Unmarshal(buf, v)
		}
		buf = append(buf, one[0])
	}
	return fmt.Errorf("longer than %d bytes", rpc.MaxPassage)
}
