package cli

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/testreap"
)

// The pager reaches a daemon on another node through the web endpoint over
// wss. Each case runs the same keystrokes twice: once through the daemon's
// unix socket, the control, and once through its web endpoint behind a TLS
// edge with an api key. Both clients run with a store and runtime dir of their
// own and may not start a daemon, so nothing local can answer for the remote
// one. Between client and daemon sits a relay the test can cut or take down.

var paintWord = regexp.MustCompile(`\b(alpha|beta|gamma|delta|lat[0-9]+)\b`)

type paintProvider struct {
	srv   *httptest.Server
	mu    sync.Mutex
	gates map[string]chan struct{}
	seen  map[string]int
	emit  map[string]time.Time
}

func newPaintProvider(t *testing.T) *paintProvider {
	t.Helper()
	p := &paintProvider{gates: map[string]chan struct{}{}, seen: map[string]int{}, emit: map[string]time.Time{}}
	p.srv = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(func() {
		p.mu.Lock()
		for _, g := range p.gates {
			select {
			case <-g:
			default:
				close(g)
			}
		}
		p.mu.Unlock()
		p.srv.Close()
	})
	return p
}

func (p *paintProvider) hold(word string) func() {
	g := make(chan struct{})
	p.mu.Lock()
	p.gates[word] = g
	p.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(g) }) }
}

func (p *paintProvider) asked(word string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen[word]
}

func (p *paintProvider) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/messages") {
		http.NotFound(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	last := lastUserText(body)
	word := "ok"
	if m := paintWord.FindString(last); m != "" {
		word = m
	}
	p.mu.Lock()
	p.seen[word]++
	gate := p.gates[word]
	p.mu.Unlock()
	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	write := func(s string) {
		_, _ = io.WriteString(w, s)
		if fl != nil {
			fl.Flush()
		}
	}
	write("event: message_start\n" +
		`data: {"type":"message_start","message":{"usage":{"input_tokens":5}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}` + "\n\n")
	delta := func(text string) {
		q, _ := json.Marshal(text)
		p.mu.Lock()
		p.emit[strings.TrimSpace(text)] = time.Now()
		p.mu.Unlock()
		write("event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + string(q) + `}}` + "\n\n")
	}
	delta(word + "-head\n\n")
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		case <-time.After(90 * time.Second):
		}
	}
	delta(word + "-tail\n")
	write("event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n")
}

func (p *paintProvider) emittedAt(token string) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.emit[token]
}

// relay pipes each connection it accepts to the daemon's socket, over TLS
// when it has a certificate. cut drops every connection it carries; down
// stops listening until up.
type cutRelay struct {
	t      *testing.T
	netw   string
	addr   string
	target string
	tls    *tls.Config
	mu     sync.Mutex
	ln     net.Listener
	conns  map[net.Conn]struct{}
}

func newRelay(t *testing.T, netw, addr, target string, cfg *tls.Config) *cutRelay {
	t.Helper()
	r := &cutRelay{t: t, netw: netw, addr: addr, target: target, tls: cfg, conns: map[net.Conn]struct{}{}}
	r.up()
	t.Cleanup(r.down)
	return r
}

func (r *cutRelay) up() {
	r.t.Helper()
	var ln net.Listener
	var err error
	if r.netw == "unix" {
		_ = os.Remove(r.addr)
	}
	ln, err = net.Listen(r.netw, r.addr)
	if err != nil {
		r.t.Fatalf("relay listen %s: %v", r.addr, err)
	}
	if r.tls != nil {
		ln = tls.NewListener(ln, r.tls)
	}
	r.addr = ln.Addr().String()
	r.mu.Lock()
	r.ln = ln
	r.mu.Unlock()
	go r.accept(ln)
}

func (r *cutRelay) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go r.pipe(c)
	}
}

func (r *cutRelay) pipe(c net.Conn) {
	u, err := net.Dial("unix", r.target)
	if err != nil {
		c.Close()
		return
	}
	r.mu.Lock()
	r.conns[c], r.conns[u] = struct{}{}, struct{}{}
	r.mu.Unlock()
	go func() { _, _ = io.Copy(u, c); u.Close() }()
	_, _ = io.Copy(c, u)
	c.Close()
	r.mu.Lock()
	delete(r.conns, c)
	delete(r.conns, u)
	r.mu.Unlock()
}

func (r *cutRelay) cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.conns {
		c.Close()
	}
}

func (r *cutRelay) down() {
	r.mu.Lock()
	if r.ln != nil {
		r.ln.Close()
		r.ln = nil
	}
	r.mu.Unlock()
	r.cut()
}

func selfSigned(t *testing.T, dir string) (*tls.Config, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "edge"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "edge.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: k}}}, path
}

type endpointRig struct {
	bin    string
	root   string
	daemon []string
	client []string
	relay  *cutRelay
	prov   *paintProvider
}

func endpointWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func endpointRun(t *testing.T, bin string, env []string, args ...string) string {
	t.Helper()
	c := limitedCommand(t, bin, args...)
	c.Env = env
	out, err := c.Output()
	if err != nil {
		var stderr []byte
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = ee.Stderr
		}
		t.Fatalf("figaro %s: %v\n%s%s", strings.Join(args, " "), err, out, stderr)
	}
	return string(out)
}

func newEndpointRig(t *testing.T, transport string) *endpointRig {
	t.Helper()
	base := "/var/tmp"
	if _, err := os.Stat(base); err != nil {
		base = os.TempDir()
	}
	root, err := os.MkdirTemp(base, "figaro-endpoint-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	r := &endpointRig{bin: smokeBinary(t), root: root, prov: newPaintProvider(t)}
	scope := testreap.Scope(t)
	dirs := func(side string) []string {
		for _, sub := range []string{"run", "state", "cache", "config/outfits", "config/troupes", "hush", "xdg", "hush-config", "hush-state", "hush-run"} {
			if err := os.MkdirAll(filepath.Join(root, side, sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		at := func(sub string) string { return filepath.Join(root, side, sub) }
		return append(hostEnvWithoutKnobs(),
			"FIGARO_RUNTIME_DIR="+at("run"), "FIGARO_STATE_DIR="+at("state"),
			"FIGARO_CACHE_DIR="+at("cache"), "FIGARO_CONFIG_DIR="+at("config"),
			"FIGARO_HUSH_APP=figaro-test-endpoint-"+side, "FIGARO_HUSH_DIR="+at("hush"),
			"FIGARO_HUSH_PASSPHRASE=figaro-endpoint-e2e", "FIGARO_HUSH_TTL=2m",
			"FIGARO_NO_ANGELUS_SCOPE=1", "HUSH_NO_AGENT_SCOPE=1", scope,
			"HUSH_CONFIG_DIR="+at("hush-config"), "HUSH_STATE_DIR="+at("hush-state"), "HUSH_RUNTIME_DIR="+at("hush-run"),
			"XDG_RUNTIME_DIR="+at("xdg"), "DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent",
			"HUSH_KEYRING_SERVICE=figaro-test-endpoint-"+side)
	}
	r.daemon = append(dirs("node"), "ANTHROPIC_API_KEY=sk-ant-held", "ANTHROPIC_BASE_URL="+r.prov.srv.URL, "FIGARO_NO_BIND=1")
	r.client = append(dirs("desk"), "FIGARO_NO_SELF_SPAWN=1", "FIGARO_TROUPE=node", "LANG=C.UTF-8")

	keyOut := limitedCommand(t, r.bin, "troupe", "apikey", "mint", "estate", "user:pager", "--static", "--ttl", "1d")
	keyOut.Env = r.daemon
	var stanza strings.Builder
	keyOut.Stderr = &stanza
	wire, err := keyOut.Output()
	if err != nil {
		t.Fatalf("apikey mint: %v\n%s", err, stanza.String())
	}
	keyFile := filepath.Join(root, "desk", "node.key")
	endpointWrite(t, keyFile, string(wire))
	block := stanza.String()[strings.Index(stanza.String(), "[[authz.api_keys]]"):]

	node := filepath.Join(root, "node")
	web := filepath.Join(node, "run", "web.sock")
	endpointWrite(t, filepath.Join(node, "config", "config.toml"), fmt.Sprintf(`default_outfit = "default"
[troupe]
name = "estate"
[endpoint.web]
path = %q
authn = "bearer"
[authz]
owner = "user:pager@troupe:estate"
[authz.peercred.uids]
"%d" = "user:pager@troupe:estate"
%s`, web, os.Getuid(), block))
	endpointWrite(t, filepath.Join(node, "config", "outfits", "default.toml"), "[system]\nprovider = \"anthropic\"\nmodel = \"claude-sonnet-4-5\"\n")
	t.Cleanup(func() {
		c := limitedCommand(t, r.bin, "stop", "--force")
		c.Env = r.daemon
		_ = c.Run()
	})
	endpointRun(t, r.bin, r.daemon, "ls")

	desk := filepath.Join(root, "desk")
	switch transport {
	case "unix":
		r.relay = newRelay(t, "unix", filepath.Join(desk, "relay.sock"), filepath.Join(node, "run", "angelus.sock"), nil)
		endpointWrite(t, filepath.Join(desk, "config", "troupes", "node.toml"), fmt.Sprintf("url = %q\n", "unix://"+r.relay.addr))
	case "wss":
		cfg, cert := selfSigned(t, desk)
		r.relay = newRelay(t, "tcp", "127.0.0.1:0", web, cfg)
		endpointWrite(t, filepath.Join(desk, "config", "troupes", "node.toml"), fmt.Sprintf("url = %q\n[auth]\nscheme = \"api-key\"\nkey_file = %q\n", "wss://"+r.relay.addr, keyFile))
		r.client = append(r.client, "SSL_CERT_FILE="+cert)
	default:
		t.Fatalf("transport %q", transport)
	}
	return r
}

func (r *endpointRig) mint(t *testing.T) (id, handle string) {
	t.Helper()
	out := endpointRun(t, r.bin, r.client, "new", "-j")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var created struct {
		AriaID string `json:"aria_id"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &created); err != nil || created.AriaID == "" {
		t.Fatalf("new -j printed no aria id: %q", out)
	}
	return created.AriaID, r.handle(t, created.AriaID)
}

func (r *endpointRig) handle(t *testing.T, id string) string {
	t.Helper()
	var st struct {
		Handle string `json:"handle"`
	}
	out := endpointRun(t, r.bin, r.client, "status", id, "-j")
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.Handle == "" {
		t.Fatalf("status -j: %q", out)
	}
	return st.Handle
}

// pane in a shell that reads no rc and runs the binary by absolute path.
func (r *endpointRig) pane(t *testing.T) *pane {
	t.Helper()
	p := newPane(t, r.client, r.bin, 110, 50)
	return p
}

func (p *pane) await(what string, within time.Duration, ok func(screen string) bool) string {
	p.t.Helper()
	deadline := time.Now().Add(within)
	for {
		s := p.visible()
		if ok(s) {
			return s
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s: not on screen within %s:\n%s", what, within, s)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (p *pane) awaitText(text string, within time.Duration) string {
	p.t.Helper()
	return p.await(fmt.Sprintf("%q", text), within, func(s string) bool { return strings.Contains(s, text) })
}

func (p *pane) awaitBody(tok string, within time.Duration) string {
	p.t.Helper()
	return p.await("body line "+tok, within, func(s string) bool { return bodyLines(s, tok) > 0 })
}

func (p *pane) compose(text string) {
	p.t.Helper()
	p.send(">")
	time.Sleep(150 * time.Millisecond)
	p.typeSlowly(text)
	p.key("C-s")
}

func endpointPagerCase(t *testing.T) {
	t.Helper()
	smokeCase(t)
	if testing.Short() {
		decline(t, "drives the real pager in tmux against a daemon; skipped under -short")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		decline(t, "tmux not available")
	}
}

func TestThePagerOverTheEndpoint(t *testing.T) {
	for _, transport := range []string{"unix", "wss"} {
		t.Run(transport, func(t *testing.T) {
			endpointPagerCase(t)
			pagerScript(t, newEndpointRig(t, transport))
		})
	}
}

func pagerScript(t *testing.T, r *endpointRig) {
	id, handle := r.mint(t)
	p := r.pane(t)
	step := func(name string, f func(t *testing.T)) {
		if !t.Run(name, func(t *testing.T) {
			p.t = t
			defer func() { p.t = nil }()
			f(t)
		}) {
			t.FailNow()
		}
		p.t = t
	}
	p.send(r.bin + " attend " + id + " && " + r.bin + " listen")
	p.key("Enter")
	p.awaitText(handle, 20*time.Second)

	step("the composer sends and a streaming turn paints live", func(t *testing.T) {
		release := r.prov.hold("alpha")
		p.compose("alpha")
		p.awaitBody("alpha-head", 20*time.Second)
		if s := p.visible(); bodyLines(s, "alpha-tail") != 0 {
			t.Fatalf("the tail painted before the provider sent it:\n%s", s)
		}
		release()
		s := p.awaitBody("alpha-tail", 20*time.Second)
		if n := bodyLines(s, "alpha-head"); n != 1 {
			t.Fatalf("alpha-head painted %d times:\n%s", n, s)
		}
		if got := r.prov.asked("alpha"); got != 1 {
			t.Fatalf("the provider was asked %d times for one send", got)
		}
	})

	step("the @arias view lists the attended figaro", func(t *testing.T) {
		p.send("l")
		p.await("the list pit on "+handle, 20*time.Second, func(s string) bool {
			for _, ln := range strings.Split(s, "\n") {
				if strings.Contains(ln, handle) && strings.Contains(ln, "Enter attend") {
					return true
				}
			}
			return false
		})
		p.key("Escape")
		p.await("the list pit closed", 10*time.Second, func(s string) bool { return !strings.Contains(s, "Enter attend") })
	})

	var child string
	step("fork branches the attended figaro and the pager follows", func(t *testing.T) {
		p.send(":")
		p.typeSlowly("fork -- beta")
		p.key("Enter")
		s := p.awaitBody("beta-tail", 30*time.Second)
		if !strings.Contains(s, "⑂ "+handle) {
			t.Fatalf("no fork marker naming %s:\n%s", handle, s)
		}
		var rows []struct {
			ID     string `json:"id"`
			Handle string `json:"handle"`
			Kind   string `json:"kind"`
		}
		out := endpointRun(t, r.bin, r.client, "list", "-j")
		_ = json.Unmarshal([]byte(out), &rows)
		for _, row := range rows {
			if row.Kind == "conversation" && row.ID != id {
				child = row.Handle
			}
		}
		if child == "" {
			t.Fatalf("no fork in the listing: %s", out)
		}
		p.awaitText(child, 10*time.Second)
	})

	step("attend-parent moves the pager back", func(t *testing.T) {
		p.send("^")
		p.awaitText("attending "+handle, 20*time.Second)
	})

	step("a cut connection mid-turn reconnects and paints the rest once", func(t *testing.T) {
		release := r.prov.hold("gamma")
		p.compose("gamma")
		p.awaitBody("gamma-head", 20*time.Second)
		r.relay.cut()
		release()
		s := p.awaitBody("gamma-tail", 30*time.Second)
		for _, tok := range []string{"gamma-head", "gamma-tail"} {
			if n := bodyLines(s, tok); n != 1 {
				t.Fatalf("%s painted %d times after the reconnect:\n%s", tok, n, s)
			}
		}
		if got := r.prov.asked("gamma"); got != 1 {
			t.Fatalf("the provider was asked %d times for one send", got)
		}
	})

	step("a send while the endpoint is down is held and delivered once it is back", func(t *testing.T) {
		r.relay.down()
		p.compose("delta")
		p.awaitText("held", 30*time.Second)
		if got := r.prov.asked("delta"); got != 0 {
			t.Fatalf("delta reached the provider with the endpoint down")
		}
		r.relay.up()
		s := p.awaitBody("delta-tail", 60*time.Second)
		if n := bodyLines(s, "delta-head"); n != 1 {
			t.Fatalf("delta-head painted %d times:\n%s", n, s)
		}
		if got := r.prov.asked("delta"); got != 1 {
			t.Fatalf("the provider was asked %d times for one held send", got)
		}
	})

	p.send("q")
	p.await("the shell prompt", 10*time.Second, func(s string) bool { return !p.alive() })
}

// The time from the provider writing a token to the token on screen, over
// each transport. Logged, not asserted: FIGARO_ENDPOINT_BENCH=1 to run.
func TestPaintLatencyOverTheEndpoint(t *testing.T) {
	endpointPagerCase(t)
	if os.Getenv("FIGARO_ENDPOINT_BENCH") == "" {
		decline(t, "set FIGARO_ENDPOINT_BENCH=1 to measure")
	}
	const turns = 20
	for _, transport := range []string{"unix", "wss"} {
		t.Run(transport, func(t *testing.T) {
			r := newEndpointRig(t, transport)
			id, handle := r.mint(t)
			p := r.pane(t)
			p.send(r.bin + " attend " + id + " && " + r.bin + " listen")
			p.key("Enter")
			p.awaitText(handle, 20*time.Second)
			var paint, raw []time.Duration
			for i := range turns {
				word := fmt.Sprintf("lat%d", i)
				p.compose(word)
				for deadline := time.Now().Add(20 * time.Second); bodyLines(p.visible(), word+"-head") == 0; {
					if time.Now().After(deadline) {
						t.Fatalf("%s-head never painted", word)
					}
				}
				paint = append(paint, time.Since(r.prov.emittedAt(word+"-head")))
				p.awaitBody(word+"-tail", 20*time.Second)
			}
			for i := range turns {
				word := fmt.Sprintf("lat%d", turns+i)
				c := limitedCommand(t, r.bin, "send", "-r", "--id", id, "--", word)
				c.Env = r.client
				out, err := c.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := c.Start(); err != nil {
					t.Fatal(err)
				}
				var got []byte
				buf := make([]byte, 4096)
				for !strings.Contains(string(got), word+"-head") {
					n, err := out.Read(buf)
					if err != nil {
						t.Fatalf("send -r ended before %s-head: %v: %q", word, err, got)
					}
					got = append(got, buf[:n]...)
				}
				raw = append(raw, time.Since(r.prov.emittedAt(word+"-head")))
				_, _ = io.Copy(io.Discard, out)
				_ = c.Wait()
			}
			load, _ := os.ReadFile("/proc/loadavg")
			t.Logf("%s paint (pane poll): %s", transport, latencySummary(paint))
			t.Logf("%s raw (send -r stdout): %s", transport, latencySummary(raw))
			t.Logf("loadavg %s", strings.TrimSpace(string(load)))
		})
	}
}

func latencySummary(ds []time.Duration) string {
	s := append([]time.Duration(nil), ds...)
	slices.Sort(s)
	q := func(f float64) time.Duration { return s[int(f*float64(len(s)-1))] }
	return fmt.Sprintf("n=%d p50=%s p90=%s max=%s", len(s), q(0.5).Round(100*time.Microsecond), q(0.9).Round(100*time.Microsecond), s[len(s)-1].Round(100*time.Microsecond))
}
