package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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
	cooldownFirstRetry = 20 * time.Second
	cooldownLastRetry  = 10 * time.Minute
	cooldownKeepPast   = 7 * 24 * time.Hour
)

type CooldownError struct {
	Endpoint   string
	NextTry    time.Time
	Probing    bool
	Unanswered bool
}

func (e *CooldownError) Error() string {
	at := e.NextTry.Format("2006-01-02 15:04:05 MST")
	switch {
	case e.Probing:
		return fmt.Sprintf("token endpoint %s is being retried now after a rate limit; next try at %s", e.Endpoint, at)
	case e.Unanswered:
		return fmt.Sprintf("token endpoint %s has not answered since its rate limit ended; next try at %s", e.Endpoint, at)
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
	write     func(path string, data []byte) error
	endpoints sync.Map
}

type cooldownState struct {
	until        time.Time
	probeExpires time.Time
	retryAt      time.Time
	misses       int
	recorded     bool
	open         bool
}

func (st *cooldownState) closed(key string, now time.Time) *CooldownError {
	switch {
	case st == nil || st.open:
		return nil
	case now.Before(st.until):
		return &CooldownError{Endpoint: key, NextTry: st.until}
	case now.Before(st.retryAt):
		return &CooldownError{Endpoint: key, NextTry: st.retryAt, Unanswered: true}
	}
	return nil
}

func (st *cooldownState) boundedAt(now time.Time) *cooldownState {
	if st == nil || st.open {
		return st
	}
	bounded := *st
	if horizon := now.Add(cooldownCeiling + cooldownSlack); bounded.until.After(horizon) {
		bounded.until, bounded.recorded = horizon.Truncate(time.Second), false
	}
	if horizon := now.Add(cooldownLastRetry); bounded.retryAt.After(horizon) {
		bounded.retryAt = horizon
	}
	if horizon := now.Add(cooldownProbeClaim); bounded.probeExpires.After(horizon) {
		bounded.probeExpires = horizon
	}
	if bounded == *st {
		return st
	}
	return &bounded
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
		write: writeNewFile,
		slack: func() time.Duration { return time.Second + rand.N(cooldownSlack-time.Second) },
	}
}

func (c *tokenCooldown) do(client *http.Client, req *http.Request) (*http.Response, error) {
	ticket, err := c.admit(req.URL)
	if err != nil {
		return nil, err
	}
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := direct.Do(req)
	if err != nil {
		c.missed(ticket)
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		c.missed(ticket)
		resp.Body.Close()
		return nil, fmt.Errorf("token endpoint %s answered HTTP %d, a redirect, which is not followed", ticket.key, resp.StatusCode)
	}
	now := c.now()
	if wait, limited := rateLimit(resp, now); limited {
		resp.Body.Close()
		return nil, c.shut(ticket, now.Add(wait+c.slack()), resp.StatusCode)
	}
	if ticket.probe != nil && endpointAnswers(resp) {
		c.reopen(ticket)
	} else {
		c.missed(ticket)
	}
	return resp, nil
}

func (c *tokenCooldown) check(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	key := cooldownKey(u)
	if closed := c.current(key, c.held(key)).closed(key, c.now()); closed != nil {
		return closed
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
		if st == nil || st.open {
			return cooldownTicket{key: key, held: held}, nil
		}
		if closed := st.closed(key, now); closed != nil {
			return cooldownTicket{}, closed
		}
		if now.Before(st.probeExpires) {
			return cooldownTicket{}, &CooldownError{Endpoint: key, NextTry: st.probeExpires, Probing: true}
		}
		probe := &cooldownState{until: st.until, probeExpires: now.Add(cooldownProbeClaim), misses: st.misses, recorded: st.recorded}
		if held.CompareAndSwap(st, probe) {
			return cooldownTicket{key: key, held: held, probe: probe}, nil
		}
	}
}

func (c *tokenCooldown) shut(t cooldownTicket, until time.Time, status int) error {
	until = until.Truncate(time.Second)
	shut := &cooldownState{until: until}
	for {
		st := t.held.Load()
		if st != nil && !st.open && !st.until.Before(until) {
			return &CooldownError{Endpoint: t.key, NextTry: st.until}
		}
		if t.held.CompareAndSwap(st, shut) {
			break
		}
	}
	path := c.keep(t.key, t.held, shut)
	slog.Warn("token endpoint is rate limiting; no token request leaves until then, or until the record is deleted", "endpoint", t.key, "status", status, "until", until, "record", path)
	return &CooldownError{Endpoint: t.key, NextTry: until}
}

func (c *tokenCooldown) keep(key string, held *atomic.Pointer[cooldownState], st *cooldownState) string {
	path, err := c.record(key, st.until)
	if err != nil {
		slog.Warn("token endpoint cooldown is held in memory only", "endpoint", key, "err", err)
	} else if path != "" {
		kept := *st
		kept.recorded = true
		held.CompareAndSwap(st, &kept)
	}
	return path
}

func (c *tokenCooldown) reopen(t cooldownTicket) {
	if t.held.CompareAndSwap(t.probe, &cooldownState{until: t.probe.until, open: true}) {
		slog.Info("token endpoint answers again", "endpoint", t.key)
		c.forget(t.key, t.probe.until)
	}
}

func (c *tokenCooldown) missed(t cooldownTicket) {
	if t.probe == nil {
		return
	}
	wait := cooldownFirstRetry
	for range t.probe.misses {
		wait = min(2*wait, cooldownLastRetry)
	}
	t.held.CompareAndSwap(t.probe, &cooldownState{until: t.probe.until, retryAt: c.now().Add(wait), misses: t.probe.misses + 1, recorded: t.probe.recorded})
}

func (c *tokenCooldown) held(key string) *atomic.Pointer[cooldownState] {
	held, _ := c.endpoints.LoadOrStore(key, new(atomic.Pointer[cooldownState]))
	return held.(*atomic.Pointer[cooldownState])
}

func (c *tokenCooldown) current(key string, held *atomic.Pointer[cooldownState]) *cooldownState {
	for {
		st := held.Load()
		if bounded := st.boundedAt(c.now()); bounded != st {
			if held.CompareAndSwap(st, bounded) && !bounded.until.Equal(st.until) {
				c.keep(key, held, bounded)
			}
			continue
		}
		records, readable := c.records(key)
		if !readable {
			return st
		}
		latest, cleared := latestDeadline(records), false
		next := &cooldownState{until: latest, recorded: true}
		if st != nil && !latest.After(st.until) {
			if _, kept := records[st.until.Unix()]; kept || st.open || !st.recorded {
				return st
			}
			next, cleared = &cooldownState{until: latest, open: true}, true
		} else if latest.IsZero() {
			return st
		}
		if held.CompareAndSwap(st, next) {
			if cleared {
				slog.Info("token endpoint cooldown was cleared: its record is gone", "endpoint", key)
			}
			return next
		}
	}
}

func (c *tokenCooldown) record(key string, until time.Time) (string, error) {
	if c.dir == "" {
		return "", nil
	}
	path := filepath.Join(c.dir, cooldownFile(key)+"."+strconv.FormatInt(until.Unix(), 10))
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return path, err
	}
	if _, err := c.usable(); err != nil {
		return path, err
	}
	err := c.write(path, []byte(key+"\n"))
	if errors.Is(err, fs.ErrExist) {
		if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode().IsRegular() {
			return path, nil
		}
	}
	return path, err
}

func (c *tokenCooldown) usable() (exists bool, err error) {
	fi, err := os.Lstat(c.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, ownPrivateDir(c.dir, fi)
}

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func latestDeadline(records map[int64]string) time.Time {
	var latest time.Time
	for secs := range records {
		if until := time.Unix(secs, 0); until.After(latest) {
			latest = until
		}
	}
	return latest
}

func (c *tokenCooldown) forget(key string, probed time.Time) {
	records, _ := c.records(key)
	for secs, path := range records {
		if secs > probed.Unix() {
			continue
		}
		c.discard(path)
	}
}

func (c *tokenCooldown) discard(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		slog.Warn("token endpoint cooldown record stays", "path", path, "err", err)
	}
}

var cooldownName = regexp.MustCompile(`^([0-9a-f]{16})\.([0-9]+)$`)

func (c *tokenCooldown) records(key string) (records map[int64]string, readable bool) {
	if c.dir == "" {
		return nil, false
	}
	if exists, err := c.usable(); err != nil || !exists {
		return nil, err == nil
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return nil, errors.Is(err, fs.ErrNotExist)
	}
	records = map[int64]string{}
	horizon, stale := c.now().Add(cooldownCeiling+cooldownSlack), c.now().Add(-cooldownKeepPast)
	for _, e := range entries {
		name := cooldownName.FindStringSubmatch(e.Name())
		if name == nil || !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(c.dir, e.Name())
		secs, err := strconv.ParseInt(name[2], 10, 64)
		switch {
		case err != nil || time.Unix(secs, 0).After(horizon) || time.Unix(secs, 0).Before(stale):
			c.discard(path)
		case name[1] == cooldownFile(key):
			records[secs] = path
		}
	}
	return records, true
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

func endpointAnswers(resp *http.Response) bool {
	switch resp.StatusCode {
	case http.StatusOK:
		return true
	case http.StatusBadRequest, http.StatusUnauthorized:
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body = &replayedBody{Reader: io.MultiReader(bytes.NewReader(raw), resp.Body), Closer: resp.Body}
		return refusalOpens(raw)
	}
	return false
}

var nestedRefusals = map[string]bool{
	"invalid_request": true, "invalid_client": true, "invalid_grant": true, "unauthorized_client": true,
	"unsupported_grant_type": true, "invalid_scope": true, "access_denied": true,
	"unsupported_response_type": true, "server_error": true,
	"authorization_pending": true, "slow_down": true, "expired_token": true,
	"authentication_error": true, "invalid_request_error": true, "permission_error": true,
}

func refusalOpens(body []byte) bool {
	var refusal struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return false
	}
	var code string
	if json.Unmarshal(refusal.Error, &code) == nil {
		return code != "" && code != "temporarily_unavailable"
	}
	var nested map[string]json.RawMessage
	if json.Unmarshal(refusal.Error, &nested) != nil {
		return false
	}
	for _, field := range []string{"type", "code"} {
		var code string
		if json.Unmarshal(nested[field], &code) == nil && nestedRefusals[code] {
			return true
		}
	}
	return false
}

type replayedBody struct {
	io.Reader
	io.Closer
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
