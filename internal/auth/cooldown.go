package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	cooldownDefault    = 10 * time.Minute
	cooldownCeiling    = 24 * time.Hour
	cooldownSlack      = 30 * time.Second
	cooldownProbeClaim = 20 * time.Second
)

type CooldownError struct {
	Endpoint string
	NextTry  time.Time
	Probing  bool
}

func (e *CooldownError) Error() string {
	at := e.NextTry.Format("2006-01-02 15:04:05")
	if e.Probing {
		return fmt.Sprintf("token endpoint %s is being retried now after a rate limit; next try at %s", e.Endpoint, at)
	}
	return fmt.Sprintf("token endpoint %s is rate limiting this host; next try at %s", e.Endpoint, at)
}

func coolingDown(err error) bool {
	var cooling *CooldownError
	return errors.As(err, &cooling)
}

type tokenCooldown struct {
	dir       string
	now       func() time.Time
	slack     func() time.Duration
	endpoints sync.Map
}

type cooldownState struct {
	until        time.Time
	probeExpires time.Time
	open         bool
}

type cooldownTicket struct {
	key   string
	held  *atomic.Pointer[cooldownState]
	probe *cooldownState
}

var tokenEndpoints = newTokenCooldown("")

func KeepTokenCooldownsIn(dir string) { tokenEndpoints = newTokenCooldown(dir) }

func newTokenCooldown(dir string) *tokenCooldown {
	return &tokenCooldown{
		dir:   dir,
		now:   time.Now,
		slack: func() time.Duration { return time.Second + rand.N(cooldownSlack-time.Second) },
	}
}

func (c *tokenCooldown) do(client *http.Client, req *http.Request) (*http.Response, error) {
	ticket, err := c.admit(req.URL)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	now := c.now()
	if wait, limited := rateLimit(resp, now); limited {
		resp.Body.Close()
		return nil, c.shut(ticket, now.Add(wait+c.slack()), resp.StatusCode)
	}
	if resp.StatusCode < http.StatusInternalServerError {
		c.reopen(ticket)
	}
	return resp, nil
}

func (c *tokenCooldown) check(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	key := cooldownKey(u)
	if st := c.current(key, c.held(key)); st != nil && !st.open && c.now().Before(st.until) {
		return &CooldownError{Endpoint: key, NextTry: st.until}
	}
	return nil
}

func (c *tokenCooldown) outwaitProbe(ctx context.Context, err error) bool {
	var cooling *CooldownError
	if !errors.As(err, &cooling) || !cooling.Probing {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(cooling.NextTry.Sub(c.now())):
		return true
	}
}

func (c *tokenCooldown) admit(u *url.URL) (cooldownTicket, error) {
	key := cooldownKey(u)
	held := c.held(key)
	for {
		st, now := c.current(key, held), c.now()
		switch {
		case st == nil || st.open:
			return cooldownTicket{key: key, held: held}, nil
		case now.Before(st.until):
			return cooldownTicket{}, &CooldownError{Endpoint: key, NextTry: st.until}
		case now.Before(st.probeExpires):
			return cooldownTicket{}, &CooldownError{Endpoint: key, NextTry: st.probeExpires, Probing: true}
		}
		probe := &cooldownState{until: st.until, probeExpires: now.Add(cooldownProbeClaim)}
		if held.CompareAndSwap(st, probe) {
			return cooldownTicket{key: key, held: held, probe: probe}, nil
		}
	}
}

func (c *tokenCooldown) shut(t cooldownTicket, until time.Time, status int) error {
	until = until.Truncate(time.Second)
	for {
		st := t.held.Load()
		if st != nil && !st.until.Before(until) {
			return &CooldownError{Endpoint: t.key, NextTry: st.until}
		}
		if t.held.CompareAndSwap(st, &cooldownState{until: until}) {
			break
		}
	}
	slog.Warn("token endpoint is rate limiting; no token request leaves until then", "endpoint", t.key, "status", status, "until", until)
	if err := c.record(t.key, until); err != nil {
		slog.Warn("token endpoint cooldown is held in memory only", "endpoint", t.key, "err", err)
	}
	return &CooldownError{Endpoint: t.key, NextTry: until}
}

func (c *tokenCooldown) reopen(t cooldownTicket) {
	if t.probe == nil {
		return
	}
	if t.held.CompareAndSwap(t.probe, &cooldownState{until: t.probe.until, open: true}) {
		slog.Info("token endpoint answers again", "endpoint", t.key)
	}
	c.forget(t.key, t.probe.until)
}

func (c *tokenCooldown) held(key string) *atomic.Pointer[cooldownState] {
	held, _ := c.endpoints.LoadOrStore(key, new(atomic.Pointer[cooldownState]))
	return held.(*atomic.Pointer[cooldownState])
}

func (c *tokenCooldown) current(key string, held *atomic.Pointer[cooldownState]) *cooldownState {
	for {
		st := held.Load()
		recorded := c.recorded(key)
		if recorded.IsZero() || (st != nil && !st.until.Before(recorded)) {
			return st
		}
		next := &cooldownState{until: recorded}
		if held.CompareAndSwap(st, next) {
			return next
		}
	}
}

func (c *tokenCooldown) record(key string, until time.Time) error {
	if c.dir == "" {
		return nil
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	name := cooldownFile(key) + "." + strconv.FormatInt(until.Unix(), 10)
	return os.WriteFile(filepath.Join(c.dir, name), []byte(key+"\n"), 0o600)
}

func (c *tokenCooldown) recorded(key string) time.Time {
	var latest time.Time
	horizon := c.now().Add(cooldownCeiling + cooldownSlack)
	for _, until := range c.deadlines(key) {
		if until.After(latest) && !until.After(horizon) {
			latest = until
		}
	}
	return latest
}

func (c *tokenCooldown) forget(key string, probed time.Time) {
	for path, until := range c.deadlines(key) {
		if until.After(probed) {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			slog.Warn("token endpoint cooldown record stays", "path", path, "err", err)
		}
	}
}

func (c *tokenCooldown) deadlines(key string) map[string]time.Time {
	if c.dir == "" {
		return nil
	}
	entries, _ := os.ReadDir(c.dir)
	out := map[string]time.Time{}
	for _, e := range entries {
		file, deadline, _ := strings.Cut(e.Name(), ".")
		if file != cooldownFile(key) {
			continue
		}
		if secs, err := strconv.ParseInt(deadline, 10, 64); err == nil {
			out[filepath.Join(c.dir, e.Name())] = time.Unix(secs, 0)
		}
	}
	return out
}

func cooldownKey(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		host += ":" + port
	}
	return scheme + "://" + host + u.EscapedPath()
}

func cooldownFile(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

func rateLimit(resp *http.Response, now time.Time) (time.Duration, bool) {
	wait, given := retryAfter(resp.Header.Get("Retry-After"), now)
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		if !given {
			wait = cooldownDefault
		}
		return wait, true
	case http.StatusServiceUnavailable:
		return wait, given
	}
	return 0, false
}

func retryAfter(header string, now time.Time) (time.Duration, bool) {
	header = strings.TrimSpace(header)
	if secs, err := strconv.ParseUint(header, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		return time.Duration(min(secs, uint64(cooldownCeiling/time.Second))) * time.Second, secs > 0
	}
	at, err := http.ParseTime(header)
	if err != nil || !at.After(now) {
		return 0, false
	}
	return min(at.Sub(now), cooldownCeiling), true
}
