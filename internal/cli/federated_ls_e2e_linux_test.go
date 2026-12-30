//go:build linux

package cli

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/peer/peertest"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/testreap"
)

type linkState string

const (
	linkNone   linkState = "no peer"
	linkLiving linkState = "a living peer"
	linkDead   linkState = "a peer that refuses"
	linkHangs  linkState = "a peer that says nothing"
	linkFar    linkState = "a peer 100 ms away"
)

const farOneWay = 50 * time.Millisecond

// farLink stands between a client and one address of the far node, and is as
// good or as bad as its state says.
type farLink struct {
	t      testing.TB
	addr   string
	netw   string
	target string
	tls    *tls.Config

	mu    sync.Mutex
	state linkState
	ln    net.Listener
	conns map[net.Conn]struct{}
}

func newFarLink(t testing.TB, netw, target string, cfg *tls.Config) *farLink {
	t.Helper()
	l := &farLink{t: t, netw: netw, target: target, tls: cfg, addr: "127.0.0.1:0", conns: map[net.Conn]struct{}{}}
	l.set(linkLiving)
	t.Cleanup(func() { l.set(linkDead) })
	return l
}

func (l *farLink) set(s linkState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state = s
	for c := range l.conns {
		c.Close()
	}
	if s == linkDead || s == linkNone {
		if l.ln != nil {
			l.ln.Close()
			l.ln = nil
		}
		return
	}
	if l.ln != nil {
		return
	}
	ln, err := net.Listen("tcp", l.addr)
	if err != nil {
		l.t.Errorf("far link: %v", err)
		return
	}
	l.ln, l.addr = ln, ln.Addr().String()
	go l.accept(ln)
}

func (l *farLink) hold(c net.Conn) linkState {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conns[c] = struct{}{}
	return l.state
}

func (l *farLink) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		state := l.hold(c)
		if state == linkHangs {
			continue
		}
		go l.carry(c, state)
	}
}

func (l *farLink) carry(c net.Conn, state linkState) {
	defer c.Close()
	delay := time.Duration(0)
	if state == linkFar {
		delay = farOneWay
	}
	if l.tls != nil {
		c = tls.Server(delayed(c, delay), l.tls)
		delay = 0
	}
	u, err := net.Dial(l.netw, l.target)
	if err != nil {
		return
	}
	defer u.Close()
	l.hold(u)
	go func() { late(u, c, delay); u.Close() }()
	late(c, u, delay)
}

type chunk struct {
	due time.Time
	b   []byte
}

func late(dst io.Writer, src io.Reader, delay time.Duration) {
	if delay == 0 {
		_, _ = io.Copy(dst, src)
		return
	}
	queue := make(chan chunk, 4096)
	go func() {
		defer close(queue)
		for {
			b := make([]byte, 32<<10)
			n, err := src.Read(b)
			if n > 0 {
				queue <- chunk{due: time.Now().Add(delay), b: b[:n]}
			}
			if err != nil {
				return
			}
		}
	}()
	for k := range queue {
		time.Sleep(time.Until(k.due))
		if _, err := dst.Write(k.b); err != nil {
			return
		}
	}
}

type delayedConn struct {
	net.Conn
	r *io.PipeReader
	w chan chunk
}

func delayed(c net.Conn, delay time.Duration) net.Conn {
	if delay == 0 {
		return c
	}
	r, pw := io.Pipe()
	d := &delayedConn{Conn: c, r: r, w: make(chan chunk, 4096)}
	go func() { late(pw, c, delay); pw.Close() }()
	go func() {
		for k := range d.w {
			time.Sleep(time.Until(k.due))
			if _, err := c.Write(k.b); err != nil {
				return
			}
		}
	}()
	return d
}

func (d *delayedConn) Read(b []byte) (int, error) { return d.r.Read(b) }

func (d *delayedConn) Write(b []byte) (int, error) {
	d.w <- chunk{due: time.Now().Add(farOneWay), b: append([]byte(nil), b...)}
	return len(b), nil
}

type seededNode struct {
	id    string
	arias []string
}

func seedNode(t testing.TB, root, name string, n int) seededNode {
	t.Helper()
	b, err := store.NewXwalBackend(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	set := func(kv ...string) form.Patch {
		keys := map[string]json.RawMessage{}
		for i := 0; i < len(kv); i += 2 {
			keys[kv[i]], _ = json.Marshal(kv[i+1])
		}
		return form.Build(form.Snapshot{}, keys, nil)
	}
	outfit, err := b.CreateOutfit("seeded", set("system.provider", "anthropic", "system.model", "claude-sonnet-4-5"))
	if err != nil {
		t.Fatal(err)
	}
	out := seededNode{id: b.NodeID()}
	for i := range n {
		id, err := b.CreateConversation(outfit)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.ApplyForm(id, set("mantra", fmt.Sprintf("%s figaro %d", name, i))); err != nil {
			t.Fatal(err)
		}
		out.arias = append(out.arias, id)
	}
	return out
}

// fedRig is two real daemons, home and far, each with a node endpoint and a
// web endpoint that takes one api key. owner is a shell on the home machine,
// guest a shell elsewhere that names the home node as its troupe. Everything
// that leaves for the far node passes a farLink.
type fedRig struct {
	t         testing.TB
	bin       string
	root      string
	homeEnv   []string
	farEnv    []string
	owner     []string
	guest     []string
	home, far seededNode
	links     []*farLink
}

func (r *fedRig) env(side string) []string {
	at := func(sub string) string {
		dir := filepath.Join(r.root, side, sub)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			r.t.Fatal(err)
		}
		return dir
	}
	at("config/outfits")
	at("config/troupes")
	return append(hostEnvWithoutKnobs(),
		"FIGARO_RUNTIME_DIR="+at("run"), "FIGARO_STATE_DIR="+at("state"),
		"FIGARO_CACHE_DIR="+at("cache"), "FIGARO_CONFIG_DIR="+at("config"),
		"FIGARO_HUSH_APP=figaro-test-fed-"+side, "FIGARO_HUSH_DIR="+at("hush"),
		"FIGARO_HUSH_PASSPHRASE=figaro-fed-e2e", "FIGARO_HUSH_TTL=2m",
		"FIGARO_NO_ANGELUS_SCOPE=1", "HUSH_NO_AGENT_SCOPE=1",
		"HUSH_CONFIG_DIR="+at("hush-config"), "HUSH_STATE_DIR="+at("hush-state"), "HUSH_RUNTIME_DIR="+at("hush-run"),
		"XDG_RUNTIME_DIR="+at("xdg"), "DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent",
		"HUSH_KEYRING_SERVICE=figaro-test-fed-"+side, "ANTHROPIC_API_KEY=sk-ant-held", "LANG=C.UTF-8")
}

func (r *fedRig) run(env []string, args ...string) string {
	r.t.Helper()
	c := limitedCommand(r.t, r.bin, args...)
	c.Env = env
	var stderr strings.Builder
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		r.t.Fatalf("figaro %s: %v\n%s%s", strings.Join(args, " "), err, out, stderr.String())
	}
	return string(out)
}

func freePort(t testing.TB) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func newFedRig(t *testing.T, homes, fars int, peered bool) *fedRig {
	t.Helper()
	root, err := os.MkdirTemp("/var/tmp", "figaro-fed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	r := &fedRig{t: t, root: root, bin: smokeBinary(t)}
	scope := testreap.Scope(t)
	prov := newPaintProvider(t)
	provided := func(env []string) []string { return append(env, "ANTHROPIC_BASE_URL="+prov.srv.URL, scope) }
	r.homeEnv, r.farEnv = provided(append(r.env("home"), "FIGARO_NO_BIND=1")), provided(append(r.env("far"), "FIGARO_NO_BIND=1"))
	r.owner = provided(append(r.env("home"), "FIGARO_NO_SELF_SPAWN=1"))
	r.guest = provided(append(r.env("guest"), "FIGARO_NO_SELF_SPAWN=1", "FIGARO_TROUPE=home"))
	r.home = seedNode(t, filepath.Join(root, "home", "state", "arias"), "home", homes)
	r.far = seedNode(t, filepath.Join(root, "far", "state", "arias"), "far", fars)

	mint := limitedCommand(t, r.bin, "troupe", "apikey", "mint", "estate", "user:pager", "--static", "--ttl", "1d", "--nodes", "all", "-j")
	mint.Env = r.homeEnv
	raw, err := mint.Output()
	if err != nil {
		t.Fatalf("apikey mint: %v\n%s", err, raw)
	}
	var key struct {
		APIKey string `json:"api_key"`
		Config string `json:"config"`
	}
	if err := json.Unmarshal(raw, &key); err != nil {
		t.Fatal(err)
	}

	pki := peertest.NewPKI(t, "fed")
	farNode, homeNode := freePort(t), freePort(t)
	farWeb, homeWeb := filepath.Join(root, "far", "run", "web.sock"), filepath.Join(root, "home", "run", "web.sock")
	node := newFarLink(t, "tcp", farNode, nil)
	edge, cert := selfSigned(t, root)
	web := newFarLink(t, "unix", farWeb, edge)
	r.links = []*farLink{node, web}

	conf := func(side, listen, webSock string, self string, peers ...config.Peer) {
		at := pki.Endpoint(self, listen)
		var b strings.Builder
		fmt.Fprintf(&b, `default_outfit = "default"
[troupe]
name = "estate"
[endpoint.web]
path = %q
authn = "bearer"
[endpoint.tls]
listen = %q
cert = %q
key = %q
client_ca = %q
`, webSock, at.Listen, at.Cert, at.Key, at.ClientCA)
		for _, p := range peers {
			fmt.Fprintf(&b, "[peers.%q]\nendpoint = %q\nidentity = %q\nca = %q\ncert = %q\nkey = %q\n", p.Node, "tls://"+p.Address, p.Identity, p.CA, p.Cert, p.Key)
		}
		fmt.Fprintf(&b, "[authz]\nowner = \"user:pager@troupe:estate\"\n[authz.peercred.uids]\n\"%d\" = \"user:pager@troupe:estate\"\n%s", os.Getuid(), key.Config)
		endpointWrite(t, filepath.Join(root, side, "config", "config.toml"), b.String())
		endpointWrite(t, filepath.Join(root, side, "config", "outfits", "default.toml"), "[system]\nprovider = \"anthropic\"\nmodel = \"claude-sonnet-4-5\"\n")
	}
	if peered {
		conf("home", homeNode, homeWeb, r.home.id, pki.Peer(r.home.id, r.far.id, node.addr))
	} else {
		conf("home", homeNode, homeWeb, r.home.id)
	}
	conf("far", farNode, farWeb, r.far.id, pki.Peer(r.far.id, r.home.id, homeNode))
	keyFile := filepath.Join(root, "node.key")
	endpointWrite(t, keyFile, key.APIKey+"\n")
	profile := func(side, name, url string) {
		endpointWrite(t, filepath.Join(root, side, "config", "troupes", name+".toml"), fmt.Sprintf("url = %q\n[auth]\nscheme = \"api-key\"\nkey_file = %q\n", "wss://"+url, keyFile))
	}
	if peered {
		profile("home", "far", web.addr)
	}
	homeEdge := newRelay(t, "tcp", "127.0.0.1:0", homeWeb, edge)
	profile("guest", "home", homeEdge.addr)
	r.owner = append(r.owner, "SSL_CERT_FILE="+cert)
	r.guest = append(r.guest, "SSL_CERT_FILE="+cert)

	for _, env := range [][]string{r.homeEnv, r.farEnv} {
		t.Cleanup(func() {
			c := limitedCommand(t, r.bin, "stop", "--force")
			c.Env = env
			_ = c.Run()
		})
		r.run(env, "ls", "-n", "1")
	}
	return r
}

const restOfASilentPeer = 11 * time.Second

func (r *fedRig) link(s linkState) {
	silent := r.links[0].state == linkHangs
	for _, l := range r.links {
		l.set(s)
	}
	if silent {
		time.Sleep(restOfASilentPeer)
	}
}

type lsTiming struct {
	local, far, all time.Duration
	err             string
}

func (r *fedRig) timeLs(env []string, args ...string) lsTiming {
	r.t.Helper()
	c := limitedCommandFor(r.t, 60*time.Second, r.bin, append([]string{"ls"}, args...)...)
	c.Env = env
	out, err := c.StdoutPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	var stderr strings.Builder
	c.Stderr = &stderr
	start := time.Now()
	if err := c.Start(); err != nil {
		r.t.Fatal(err)
	}
	var got lsTiming
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if got.local == 0 && strings.Contains(lines.Text(), "home figaro") {
			got.local = time.Since(start)
		}
		if got.far == 0 && strings.Contains(lines.Text(), "far figaro") {
			got.far = time.Since(start)
		}
	}
	if err := c.Wait(); err != nil {
		got.err = err.Error()
	}
	got.all = time.Since(start)
	for _, l := range strings.Split(stderr.String(), "\n") {
		if strings.Contains(l, "node ") || strings.Contains(l, "peer") {
			got.err += " " + l
		}
	}
	return got
}

func (r *fedRig) timeRun(env []string, args ...string) (time.Duration, string) {
	r.t.Helper()
	c := limitedCommandFor(r.t, 60*time.Second, r.bin, args...)
	c.Env = env
	start := time.Now()
	out, err := c.CombinedOutput()
	took := time.Since(start)
	if err != nil {
		return took, strings.TrimSpace(lastLineOf(string(out)))
	}
	return took, ""
}

func lastLineOf(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndex(s, "\n")+1:]
}

func (r *fedRig) openPager(t *testing.T, env []string, id string) *pane {
	t.Helper()
	p := newPane(t, env, r.bin, 140, 50)
	p.send(r.bin + " attend " + id + " && " + r.bin + " listen")
	p.key("Enter")
	p.await("the pager", 30*time.Second, func(s string) bool { return strings.Contains(s, "live") })
	return p
}

func (p *pane) firstSight(within time.Duration, wants ...func(string) bool) []time.Duration {
	p.t.Helper()
	start := time.Now()
	seen := make([]time.Duration, len(wants))
	for time.Since(start) < within {
		s := p.visible()
		left := 0
		for i, ok := range wants {
			if seen[i] == 0 && ok(s) {
				seen[i] = time.Since(start)
			}
			if seen[i] == 0 {
				left++
			}
		}
		if left == 0 {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	return seen
}

func underLine(screen, text string) string {
	lines := strings.Split(screen, "\n")
	for i, l := range lines[:len(lines)-1] {
		if strings.Contains(l, text) {
			if next := strings.TrimSpace(lines[i+1]); strings.Contains(next, "─ ") && !strings.Contains(next, "loading") {
				return next
			}
		}
	}
	return ""
}

func times(text string, n int) func(string) bool {
	return func(s string) bool { return strings.Count(s, text) >= n }
}

// The rows of the machine in front of you are on the terminal at once, in ls and
// in the pager's :ls, whatever became of the peer; what is known of the peer is
// one line. A silent peer once held ls for ten seconds and then failed it. The
// owner at his terminal holds no bearer, so no peer is asked for him.
func TestAPeerInAnyStateHoldsNobodysOwnRows(t *testing.T) {
	endpointPagerCase(t)
	r := newFedRig(t, 8, 4, true)
	const soon = 2 * time.Second
	for _, state := range []linkState{linkLiving, linkDead, linkHangs, linkFar} {
		t.Run(string(state), func(t *testing.T) {
			r.link(state)
			// The panes of the case before stopped the daemon as they closed.
			r.run(r.homeEnv, "ls", "-n", "1")
			for name, env := range map[string][]string{"owner": r.owner, "guest": r.guest} {
				got := r.timeLs(env, "-a")
				if got.local == 0 || got.local > soon {
					t.Errorf("%s: ls showed this node's rows after %s: %s", name, got.local, got.err)
				}
				asks, lives := name == "guest", state == linkLiving || state == linkFar
				if (asks && lives) != (got.far > 0) {
					t.Errorf("%s: ls showed the peer's rows after %s: %s", name, got.far, got.err)
				}
				if n := strings.Count(got.err, "is unreachable"); asks && !lives && n != 1 {
					t.Errorf("%s: a dead peer is %d lines, want one: %s", name, n, got.err)
				}
				p := r.openPager(t, env, r.home.arias[0])
				p.send("l")
				if took := p.firstSight(soon, times("home figaro", 4))[0]; took == 0 {
					t.Errorf("%s: :ls did not show this node's rows within %s:\n%s", name, soon, p.visible())
				}
				_, _ = p.run("kill-server")
			}
		})
	}
}

// Numbers for the page, not a verdict: FIGARO_FED_BENCH names the file they go to.
func TestMeasureAPeerInEveryState(t *testing.T) {
	out := os.Getenv("FIGARO_FED_BENCH")
	if out == "" {
		t.Skip("FIGARO_FED_BENCH names no file for the numbers")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	count := func(k string, def int) int {
		if n, err := strconv.Atoi(os.Getenv(k)); err == nil {
			return n
		}
		return def
	}
	homes, fars, rounds := count("FIGARO_FED_HOMES", 1500), count("FIGARO_FED_FARS", 500), count("FIGARO_FED_TIMES", 5)
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	say := func(state linkState, who, what string, took time.Duration, note string) {
		fmt.Fprintf(f, "%s\t%s\t%s\t%.1f\t%s\n", state, who, what, float64(took.Microseconds())/1000, note)
	}
	for _, peered := range []bool{false, true} {
		r := newFedRig(t, homes, fars, peered)
		states := []linkState{linkNone}
		if peered {
			states = []linkState{linkLiving, linkDead, linkHangs, linkFar}
		}
		for _, state := range states {
			if peered {
				r.link(state)
			}
			for _, who := range []struct {
				name string
				env  []string
			}{{"owner", r.owner}, {"guest", r.guest}} {
				for range rounds {
					got := r.timeLs(who.env, "-a")
					say(state, who.name, "ls: first local row", got.local, got.err)
					say(state, who.name, "ls: first far row", got.far, "")
					say(state, who.name, "ls: done", got.all, "")
				}
				took, note := r.timeRun(who.env, "send", "-f", "--id", r.home.arias[1], "--", "hi")
				say(state, who.name, "send to a local figaro", took, note)
				if peered {
					took, note = r.timeRun(who.env, "send", "-f", "--id", r.far.id+"/"+r.far.arias[1], "--", "hi")
					say(state, who.name, "send to a far figaro", took, note)
				}
				took, note = r.timeRun(who.env, "status", strings.Repeat("ab", 16))
				say(state, who.name, "an id nobody has", took, note)
				p := r.openPager(t, who.env, r.home.arias[0])
				for range rounds {
					p.send("l")
					say(state, who.name, ":ls: first local row", p.firstSight(15*time.Second, times("home figaro", 4))[0], "")
					if peered {
						p.key("Escape")
						p.await("the list closed", 20*time.Second, func(s string) bool { return !strings.Contains(s, "Enter attend") })
						p.send(":")
						p.typeSlowly("ls -n 5")
						p.key("Enter")
						p.await("the short list", 20*time.Second, times("home figaro", 4))
						if r.far.id < r.home.id {
							p.key("Home")
						} else {
							p.key("End")
						}
						p.await("the peer's line", 20*time.Second, times(r.far.id[:8], 1))
						p.send("l")
						took := p.firstSight(40*time.Second, func(s string) bool { return underLine(s, r.far.id[:8]) != "" })[0]
						say(state, who.name, ":ls: the peer opened", took, underLine(p.visible(), r.far.id[:8]))
					}
					if os.Getenv("FIGARO_FED_SHOW") != "" {
						t.Logf("%s, %s:\n%s", state, who.name, p.visible())
					}
					p.key("Escape")
					p.await("the list closed", 20*time.Second, func(s string) bool { return !strings.Contains(s, "Enter attend") })
				}
				_, _ = p.run("kill-server")
			}
		}
	}
}
