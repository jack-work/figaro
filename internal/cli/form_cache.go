package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/mark"
	"github.com/jack-work/figaro/sdk"
)

var callerComputedForms = []string{rpc.AriasFormID, rpc.GlobalAriasFormID, rpc.TopologyFormID, rpc.RecentFormID}

type cachedForm struct {
	Incarnation uint64          `json:"incarnation"`
	Version     uint64          `json:"version"`
	Snapshot    form.Snapshot   `json:"snapshot"`
	Access      *rpc.FormAccess `json:"access,omitempty"`
	View        *rpc.FormView   `json:"view,omitempty"`
}

type formCache struct{ path string }

func formCacheOf(ep sdk.Addr) *formCache {
	_, id := rpc.SplitNode(ep.ID)
	if !slices.Contains(callerComputedForms, id) {
		return nil
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{ep.Endpoint.Scheme + "://" + ep.Endpoint.Address, ep.ID, strings.TrimSpace(os.Getenv("FIGARO_ARIA"))}, "\x00")))
	return &formCache{path: filepath.Join(boot.CacheDir(), "forms", hex.EncodeToString(sum[:16])+".json")}
}

type heldCache struct {
	file os.FileInfo
	held cachedForm
}

var decodedCaches struct {
	sync.Mutex
	byPath map[string]heldCache
}

func sameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func (c *formCache) load() (cachedForm, bool) {
	f, err := os.Open(c.path)
	if err != nil {
		return cachedForm{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return cachedForm{}, false
	}
	decodedCaches.Lock()
	if d, ok := decodedCaches.byPath[c.path]; ok && sameFile(d.file, st) {
		decodedCaches.Unlock()
		return d.held, true
	}
	decodedCaches.Unlock()
	var held cachedForm
	raw, err := io.ReadAll(f)
	if err != nil || json.Unmarshal(raw, &held) != nil || held.Incarnation == 0 {
		return cachedForm{}, false
	}
	c.remember(st, held)
	return held, true
}

func (c *formCache) remember(file os.FileInfo, held cachedForm) {
	decodedCaches.Lock()
	defer decodedCaches.Unlock()
	if decodedCaches.byPath == nil {
		decodedCaches.byPath = map[string]heldCache{}
	}
	decodedCaches.byPath[c.path] = heldCache{file: file, held: held}
}

func (c *formCache) save(held cachedForm) {
	if held.Incarnation == 0 {
		return
	}
	raw, err := json.Marshal(held)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return
	}
	tmp := c.path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) != nil {
		return
	}
	st, err := os.Stat(tmp)
	if err == nil && os.Rename(tmp, c.path) == nil {
		c.remember(st, held)
	}
}

type resumeFetch func(ctx context.Context, client string, since, incarnation uint64) (*rpc.FormResponse, error)

type resumingTransport struct {
	set   func(ctx context.Context, req rpc.SetRequest) (*rpc.SetResponse, error)
	fetch resumeFetch
	shown func(*rpc.FormResponse)
	cache *formCache

	mu     sync.Mutex
	held   cachedForm
	primed bool
}

func newResumingTransport(cache *formCache, fetch resumeFetch, set func(context.Context, rpc.SetRequest) (*rpc.SetResponse, error), shown func(*rpc.FormResponse)) *resumingTransport {
	t := &resumingTransport{set: set, fetch: fetch, shown: shown, cache: cache}
	t.held, t.primed = cache.load()
	return t
}

func (t *resumingTransport) Set(ctx context.Context, req rpc.SetRequest) (*rpc.SetResponse, error) {
	return t.set(ctx, req)
}

func (t *resumingTransport) Primed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.primed
}

func (t *resumingTransport) Load(ctx context.Context, client string) (*rpc.FormResponse, error) {
	t.mu.Lock()
	held, primed := t.held, t.primed
	t.primed = false
	t.mu.Unlock()
	if primed {
		mark.Mark("form.load", "from", "cache", "version", held.Version)
		resp := &rpc.FormResponse{Snapshot: held.Snapshot, Access: held.Access, View: held.View}
		t.present(resp)
		return resp, nil
	}
	done := mark.Span("form.load", "from", "daemon", "since", held.Version)
	resp, err := t.fetch(ctx, client, held.Version, held.Incarnation)
	if err != nil {
		done("err", err.Error())
		return nil, err
	}
	if mark.Enabled() {
		raw, _ := json.Marshal(resp)
		done("delta", resp.Delta, "version", resp.Version, "patches", len(resp.Patches), "bytes", len(raw))
	}
	if resp.Delta {
		if resp.Incarnation != held.Incarnation || held.Incarnation == 0 {
			return t.fetch(ctx, client, 0, 0)
		}
		snap := held.Snapshot
		for _, p := range resp.Patches {
			snap = snap.Apply(p.Patch)
		}
		whole := *resp
		whole.Snapshot, whole.Delta, whole.Patches = snap, false, nil
		if whole.Access == nil {
			whole.Access = held.Access
		}
		if whole.View == nil {
			whole.View = held.View
		}
		resp = &whole
	}
	t.replace(cachedForm{Incarnation: resp.Incarnation, Version: resp.Version, Snapshot: resp.Snapshot, Access: resp.Access, View: resp.View})
	t.present(resp)
	return resp, nil
}

func (t *resumingTransport) replace(held cachedForm) {
	t.mu.Lock()
	t.held = held
	t.mu.Unlock()
	t.cache.save(held)
}

func (t *resumingTransport) present(resp *rpc.FormResponse) {
	if t.shown != nil {
		t.shown(resp)
	}
}

func (t *resumingTransport) keep(held cachedForm) {
	t.mu.Lock()
	if held.Incarnation == t.held.Incarnation && held.Version < t.held.Version {
		t.mu.Unlock()
		return
	}
	t.held = held
	t.mu.Unlock()
	t.cache.save(held)
}

func (t *resumingTransport) Keep(snap form.Snapshot, incarnation, version uint64) {
	t.mu.Lock()
	held := t.held
	t.mu.Unlock()
	held.Snapshot, held.Incarnation, held.Version = snap, incarnation, version
	t.keep(held)
}
