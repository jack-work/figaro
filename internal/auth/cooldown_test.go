package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSlack = 5 * time.Second

type tokenAnswer struct {
	status     int
	retryAfter string
	location   string
	body       string
	drop       bool
	hold       chan struct{}
}

var (
	mints       = tokenAnswer{status: http.StatusOK}
	refuses     = tokenAnswer{status: http.StatusUnauthorized, body: `{"error":"invalid_client"}`}
	breaks      = tokenAnswer{status: http.StatusBadGateway}
	drops       = tokenAnswer{drop: true}
	limits1933  = tokenAnswer{status: http.StatusTooManyRequests, retryAfter: "1933"}
	limitsBare  = tokenAnswer{status: http.StatusTooManyRequests}
	unavailable = tokenAnswer{status: http.StatusServiceUnavailable, retryAfter: "60"}
)

type cooldownWorld struct {
	t       *testing.T
	srv     *httptest.Server
	dir     string
	elapsed atomic.Int64
	mu      sync.Mutex
	answers map[string][]tokenAnswer
	sent    map[string]int
	creds   map[string]*ClientCredentials
}

var worldStart = time.Unix(1_700_000_000, 0)

func (w *cooldownWorld) now() time.Time { return worldStart.Add(time.Duration(w.elapsed.Load())) }

func (w *cooldownWorld) count(endpoint string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sent[endpoint]
}

func newCooldownWorld(t *testing.T, answers map[string][]tokenAnswer) *cooldownWorld {
	t.Helper()
	w := &cooldownWorld{t: t, dir: filepath.Join(t.TempDir(), "token-cooldown"), answers: answers, sent: map[string]int{}, creds: map[string]*ClientCredentials{}}
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		endpoint := strings.TrimPrefix(r.URL.Path, "/")
		w.mu.Lock()
		script := w.answers[endpoint]
		n := w.sent[endpoint]
		w.sent[endpoint]++
		w.mu.Unlock()
		a := script[min(n, len(script)-1)]
		if a.hold != nil {
			<-a.hold
		}
		if a.drop {
			panic(http.ErrAbortHandler)
		}
		if a.retryAfter != "" {
			rw.Header().Set("Retry-After", a.retryAfter)
		}
		if a.location != "" {
			rw.Header().Set("Location", a.location)
		}
		rw.WriteHeader(a.status)
		if a.body != "" {
			fmt.Fprint(rw, a.body)
		} else if a.status == http.StatusOK {
			fmt.Fprintf(rw, `{"access_token":"tok-%d","token_type":"bearer","expires_in":300}`, n+1)
		}
	}))
	t.Cleanup(w.srv.Close)
	before := tokenEndpoints
	t.Cleanup(func() { tokenEndpoints = before })
	w.restart()
	return w
}

func (w *cooldownWorld) restart() {
	tokenEndpoints = newTokenCooldown(w.dir)
	tokenEndpoints.now = w.now
	tokenEndpoints.slack = func() time.Duration { return testSlack }
	clear(w.creds)
}

func (w *cooldownWorld) cred(who string) *ClientCredentials {
	if c, ok := w.creds[who]; ok {
		return c
	}
	name, endpoint, _ := strings.Cut(who, "@")
	c := &ClientCredentials{TokenURL: w.srv.URL + "/" + endpoint, ClientID: name, Secret: secretFile(w.t), Now: w.now}
	w.creds[who] = c
	return c
}

func outcome(err error) string {
	var cooling *CooldownError
	switch {
	case err == nil:
		return "token"
	case errors.As(err, &cooling) && cooling.Probing:
		return "probing"
	case errors.As(err, &cooling) && cooling.Unanswered:
		return "unanswered"
	case errors.As(err, &cooling):
		return "cooling"
	}
	return "error"
}

type cooldownStep struct {
	at      time.Duration
	restart bool
	plant   time.Duration
	who     string
	want    string
	sent    map[string]int
}

func unansweredFor(from time.Duration, sent int, waits ...int) []cooldownStep {
	var steps []cooldownStep
	for _, secs := range waits {
		from += time.Duration(secs) * time.Second
		steps = append(steps, cooldownStep{at: from - 1, who: "b@x", want: "unanswered", sent: map[string]int{"x": sent}})
		sent++
		steps = append(steps, cooldownStep{at: from, who: "a@x", want: "error", sent: map[string]int{"x": sent}})
	}
	return steps
}

func TestATokenEndpointsRateLimitIsHonoured(t *testing.T) {
	const wait = 1933 * time.Second
	for name, tc := range map[string]struct {
		answers map[string][]tokenAnswer
		steps   []cooldownStep
	}{
		"three credentials and a restart send one request before the deadline and one probe after it": {
			answers: map[string][]tokenAnswer{"x": {limits1933, mints}},
			steps: []cooldownStep{
				{at: 0, who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: 0, who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: time.Minute, who: "b@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: 10 * time.Minute, restart: true, who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: 10 * time.Minute, who: "c@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: wait, who: "b@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: wait + testSlack, who: "c@x", want: "token", sent: map[string]int{"x": 2}},
				{at: wait + testSlack, who: "a@x", want: "token", sent: map[string]int{"x": 3}},
			},
		},
		"a record another process left holds, up to a day ahead": {
			answers: map[string][]tokenAnswer{"x": {mints}},
			steps: []cooldownStep{
				{plant: 23 * time.Hour, who: "a@x", want: "cooling", sent: map[string]int{"x": 0}},
				{at: 23*time.Hour - 1, who: "a@x", want: "cooling", sent: map[string]int{"x": 0}},
				{at: 23 * time.Hour, who: "a@x", want: "token", sent: map[string]int{"x": 1}},
			},
		},
		"a record further ahead than any endpoint may ask for is removed, and never ripens": {
			answers: map[string][]tokenAnswer{"x": {mints}},
			steps: []cooldownStep{
				{plant: 48 * time.Hour, who: "a@x", want: "token", sent: map[string]int{"x": 1}},
				{at: 47 * time.Hour, restart: true, who: "a@x", want: "token", sent: map[string]int{"x": 2}},
			},
		},
		"another issuer is not held": {
			answers: map[string][]tokenAnswer{"x": {limits1933}, "y": {mints}},
			steps: []cooldownStep{
				{who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{who: "a@y", want: "token", sent: map[string]int{"x": 1, "y": 1}},
			},
		},
		"a 429 that names no wait holds for ten minutes": {
			answers: map[string][]tokenAnswer{"x": {limitsBare, mints}},
			steps: []cooldownStep{
				{who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: 10 * time.Minute, who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: 10*time.Minute + testSlack, who: "a@x", want: "token", sent: map[string]int{"x": 2}},
			},
		},
		"a probe that is limited again closes the endpoint again, across a restart": {
			answers: map[string][]tokenAnswer{"x": {limits1933, limits1933, mints}},
			steps: []cooldownStep{
				{who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: wait + testSlack, who: "a@x", want: "cooling", sent: map[string]int{"x": 2}},
				{at: wait + 2*testSlack, restart: true, who: "b@x", want: "cooling", sent: map[string]int{"x": 2}},
				{at: 2 * (wait + testSlack), who: "b@x", want: "token", sent: map[string]int{"x": 3}},
			},
		},
		"an endpoint that opened stays open after a restart": {
			answers: map[string][]tokenAnswer{"x": {limits1933, mints, breaks, mints}},
			steps: []cooldownStep{
				{who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: wait + testSlack, who: "a@x", want: "token", sent: map[string]int{"x": 2}},
				{at: wait + testSlack, restart: true, who: "a@x", want: "error", sent: map[string]int{"x": 3}},
				{at: wait + testSlack, who: "b@x", want: "token", sent: map[string]int{"x": 4}},
			},
		},
		"a refused probe still answers, so the next credential goes": {
			answers: map[string][]tokenAnswer{"x": {limits1933, refuses, mints}},
			steps: []cooldownStep{
				{who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: wait + testSlack, who: "a@x", want: "error", sent: map[string]int{"x": 2}},
				{at: wait + testSlack, who: "b@x", want: "token", sent: map[string]int{"x": 3}},
			},
		},
		"probes that open nothing wait 20 s, doubling to 10 min, until an answer or a new limit": {
			answers: map[string][]tokenAnswer{"x": {limits1933, drops, breaks, breaks, breaks, breaks, breaks, breaks, limits1933, breaks, mints, limits1933, breaks, mints}},
			steps: append(append([]cooldownStep{
				{who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{at: wait + testSlack, who: "a@x", want: "error", sent: map[string]int{"x": 2}},
			},
				unansweredFor(wait+testSlack, 2, 20, 40, 80, 160, 320, 600)...),
				cooldownStep{at: wait + testSlack + 1820*time.Second, who: "a@x", want: "cooling", sent: map[string]int{"x": 9}},
				cooldownStep{at: 2*(wait+testSlack) + 1820*time.Second, who: "a@x", want: "error", sent: map[string]int{"x": 10}},
				cooldownStep{at: 2*(wait+testSlack) + 1840*time.Second - 1, who: "b@x", want: "unanswered", sent: map[string]int{"x": 10}},
				cooldownStep{at: 2*(wait+testSlack) + 1840*time.Second, who: "b@x", want: "token", sent: map[string]int{"x": 11}},
				cooldownStep{at: 2*(wait+testSlack) + 1840*time.Second, who: "a@x", want: "cooling", sent: map[string]int{"x": 12}},
				cooldownStep{at: 3*(wait+testSlack) + 1840*time.Second, who: "a@x", want: "error", sent: map[string]int{"x": 13}},
				cooldownStep{at: 3*(wait+testSlack) + 1860*time.Second, who: "a@x", want: "token", sent: map[string]int{"x": 14}},
			),
		},
		"a 503 with Retry-After holds, a bad gateway does not": {
			answers: map[string][]tokenAnswer{"x": {unavailable}, "y": {breaks, mints}},
			steps: []cooldownStep{
				{who: "a@x", want: "cooling", sent: map[string]int{"x": 1}},
				{who: "b@x", want: "cooling", sent: map[string]int{"x": 1}},
				{who: "a@y", want: "error", sent: map[string]int{"x": 1, "y": 1}},
				{who: "a@y", want: "token", sent: map[string]int{"x": 1, "y": 2}},
			},
		},
		"a live token is served through a cooldown until it really expires": {
			answers: map[string][]tokenAnswer{"x": {mints, limits1933}},
			steps: []cooldownStep{
				{who: "a@x", want: "token", sent: map[string]int{"x": 1}},
				{at: time.Minute, who: "b@x", want: "cooling", sent: map[string]int{"x": 2}},
				{at: 2 * time.Minute, who: "a@x", want: "token", sent: map[string]int{"x": 2}},
				{at: 299 * time.Second, who: "a@x", want: "token", sent: map[string]int{"x": 2}},
				{at: 300 * time.Second, who: "a@x", want: "cooling", sent: map[string]int{"x": 2}},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCooldownWorld(t, tc.answers)
			for i, s := range tc.steps {
				w.elapsed.Store(int64(s.at))
				if s.restart {
					w.restart()
				}
				if s.plant != 0 {
					_, err := tokenEndpoints.record(w.srv.URL+"/x", worldStart.Add(s.plant))
					require.NoError(t, err)
				}
				_, err := w.cred(s.who).Resolve()
				require.Equal(t, s.want, outcome(err), "step %d: %s at %s: %v", i, s.who, s.at, err)
				for endpoint, n := range s.sent {
					require.Equal(t, n, w.count(endpoint), "step %d: requests at %s", i, endpoint)
				}
			}
		})
	}
}

func TestOnlyTheEndpointsOwnAnswerOpensIt(t *testing.T) {
	const page = "<html>sign in</html>"
	for name, tc := range map[string]struct {
		probe tokenAnswer
		opens bool
	}{
		"200":                               {mints, true},
		"400 with an OAuth error":           {tokenAnswer{status: 400, body: `{"error":"invalid_grant","error_description":"x"}`}, true},
		"401 with an OAuth error":           {refuses, true},
		"400 that is a page":                {tokenAnswer{status: 400, body: page}, false},
		"401 that is a page":                {tokenAnswer{status: 401, body: page}, false},
		"401 with no body":                  {tokenAnswer{status: 401}, false},
		"401 whose error is empty":          {tokenAnswer{status: 401, body: `{"error":""}`}, false},
		"401 whose error is not a string":   {tokenAnswer{status: 401, body: `{"error":{"code":401}}`}, false},
		"401 whose error is null":           {tokenAnswer{status: 401, body: `{"error":null}`}, false},
		"400 slow_down":                     {tokenAnswer{status: 400, body: `{"error":"slow_down"}`}, true},
		"400 temporarily_unavailable":       {tokenAnswer{status: 400, body: `{"error":"temporarily_unavailable"}`}, false},
		"400 nested OAuth type":             {tokenAnswer{status: 400, body: `{"error":{"type":"invalid_grant","message":"x"}}`}, true},
		"400 nested device code":            {tokenAnswer{status: 400, body: `{"error":{"type":"error","code":"expired_token"}}`}, true},
		"400 nested unavailable":            {tokenAnswer{status: 400, body: `{"error":{"code":"temporarily_unavailable"}}`}, false},
		"400 nested code of its own":        {tokenAnswer{status: 400, body: `{"error":{"type":"gateway_error"}}`}, false},
		"401 nested authentication_error":   {tokenAnswer{status: 401, body: `{"type":"error","error":{"type":"authentication_error","message":"x"}}`}, true},
		"400 nested invalid_request_error":  {tokenAnswer{status: 400, body: `{"type":"error","error":{"type":"invalid_request_error","message":"x"}}`}, true},
		"400 nested permission_error":       {tokenAnswer{status: 400, body: `{"type":"error","error":{"type":"permission_error","message":"x"}}`}, true},
		"403 nested permission_error":       {tokenAnswer{status: 403, body: `{"type":"error","error":{"type":"permission_error","message":"x"}}`}, false},
		"400 nested overloaded_error":       {tokenAnswer{status: 400, body: `{"type":"error","error":{"type":"overloaded_error","message":"x"}}`}, false},
		"400 nested rate_limit_error":       {tokenAnswer{status: 400, body: `{"type":"error","error":{"type":"rate_limit_error","message":"x"}}`}, false},
		"400 nested api_error":              {tokenAnswer{status: 400, body: `{"type":"error","error":{"type":"api_error","message":"x"}}`}, false},
		"400 nested message only":           {tokenAnswer{status: 400, body: `{"error":{"message":"invalid_grant"}}`}, false},
		"401 with JSON that names no error": {tokenAnswer{status: 401, body: `{"message":"no"}`}, false},
		"302 to nowhere":                    {tokenAnswer{status: 302}, false},
		"302 to a page that answers 200":    {tokenAnswer{status: 302, location: "/page"}, false},
		"403 with an OAuth error":           {tokenAnswer{status: 403, body: `{"error":"access_denied"}`}, false},
		"404":                               {tokenAnswer{status: 404, body: page}, false},
		"500 with an OAuth error":           {tokenAnswer{status: 500, body: `{"error":"server_error"}`}, false},
		"502":                               {breaks, false},
		"a dropped connection":              {drops, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCooldownWorld(t, map[string][]tokenAnswer{
				"x":    {limits1933, tc.probe, mints},
				"page": {{status: 200, body: page}},
			})
			_, err := w.cred("a@x").Resolve()
			require.Equal(t, "cooling", outcome(err))
			w.elapsed.Store(int64(1933*time.Second + testSlack))
			_, _ = w.cred("a@x").Resolve()
			require.Equal(t, 2, w.count("x"))

			want, sent := "unanswered", 2
			if tc.opens {
				want, sent = "token", 3
			}
			_, err = w.cred("b@x").Resolve()
			assert.Equal(t, want, outcome(err), "%v", err)
			assert.Equal(t, sent, w.count("x"))

			w.elapsed.Add(int64(20 * time.Second))
			_, err = w.cred("c@x").Resolve()
			assert.NoError(t, err, "the next probe goes 20 s later")
			assert.Equal(t, sent+1, w.count("x"))
			assert.Zero(t, w.count("page"))
		})
	}
}

func TestAProbeThatNeverComesBackHoldsItsClaimForTwentySeconds(t *testing.T) {
	release := make(chan struct{})
	late := mints
	late.hold = release
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933, late, limits1933}})
	lost, next := w.cred("lost@x"), w.cred("next@x")
	_, err := lost.Resolve()
	require.Equal(t, "cooling", outcome(err))
	due := int64(1933*time.Second + testSlack)
	w.elapsed.Store(due)
	came := make(chan error, 1)
	go func() { _, err := lost.Resolve(); came <- err }()
	for w.count("x") < 2 {
		time.Sleep(time.Millisecond)
	}
	w.elapsed.Store(due + int64(20*time.Second) - 1)
	_, err = next.Resolve()
	assert.Equal(t, "probing", outcome(err), "%v", err)
	w.elapsed.Store(due + int64(20*time.Second))
	_, err = next.Resolve()
	assert.Equal(t, "cooling", outcome(err), "%v", err)
	require.Equal(t, 3, w.count("x"))

	close(release)
	require.NoError(t, <-came)
	for _, when := range []string{"at once", "after a restart"} {
		_, err = w.cred("other@x").Resolve()
		assert.Equal(t, "cooling", outcome(err), "a late answer opened a newer limit %s", when)
		w.restart()
	}
	assert.Equal(t, 3, w.count("x"))
}

func TestAProbeLeavesItsAnswerForTheCallerToRead(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {
		{status: 400, body: `{"error":"slow_down","interval":42}`},
	}})
	endpoint := w.srv.URL + "/x"
	closeEndpoint(t, endpoint, cooldownState{until: worldStart})
	_, next, err := pollDeviceToken(context.Background(), DeviceCodeConfig{ClientID: "c", TokenURL: endpoint}, "code", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 42*time.Second, next)
	assert.NoError(t, tokenEndpoints.check(endpoint))
}

func resolveTogether(creds []*ClientCredentials) []error {
	errs := make([]error, len(creds))
	var wg sync.WaitGroup
	for i, c := range creds {
		wg.Go(func() { _, errs[i] = c.Resolve() })
	}
	wg.Wait()
	return errs
}

func TestABurstOnOneCredentialSendsOneRequest(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933}})
	burst := make([]*ClientCredentials, 16)
	for i := range burst {
		burst[i] = w.cred("rou2@x")
	}
	for _, err := range resolveTogether(burst) {
		assert.Equal(t, "cooling", outcome(err))
	}
	assert.Equal(t, 1, w.count("x"))
}

// The limit of a cooldown nobody waits on: credentials already in flight when
// the first 429 arrives are not called back. They cost one request each, once.
func TestCredentialsAlreadyInFlightCostOneRequestEachAndNoMore(t *testing.T) {
	const n = 8
	release := make(chan struct{})
	held := limits1933
	held.hold = release
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {held}})
	creds := make([]*ClientCredentials, n)
	for i := range creds {
		creds[i] = w.cred(fmt.Sprintf("c%d@x", i))
	}
	go func() {
		for w.count("x") < n {
			time.Sleep(time.Millisecond)
		}
		close(release)
	}()
	for _, err := range resolveTogether(creds) {
		assert.Equal(t, "cooling", outcome(err))
	}
	require.Equal(t, n, w.count("x"))
	resolveTogether(creds)
	assert.Equal(t, n, w.count("x"), "nothing more leaves before the deadline")
}

func TestOnlyTheProbeLeavesUntilItIsAnswered(t *testing.T) {
	release := make(chan struct{})
	probe := mints
	probe.hold = release
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933, probe, mints}})
	others := make([]*ClientCredentials, 8)
	for i := range others {
		others[i] = w.cred(fmt.Sprintf("c%d@x", i))
	}
	first := w.cred("first@x")
	_, err := first.Resolve()
	require.Equal(t, "cooling", outcome(err))

	w.elapsed.Store(int64(1933*time.Second + testSlack))
	probed := make(chan error, 1)
	go func() { _, err := first.Resolve(); probed <- err }()
	for w.count("x") < 2 {
		time.Sleep(time.Millisecond)
	}
	for _, err := range resolveTogether(others) {
		assert.Equal(t, "probing", outcome(err))
	}
	assert.Equal(t, 2, w.count("x"))
	close(release)
	require.NoError(t, <-probed)
	for _, err := range resolveTogether(others) {
		assert.NoError(t, err)
	}
}

func TestAnAnswerFromBeforeTheLimitOpensNothing(t *testing.T) {
	release := make(chan struct{})
	early := mints
	early.hold = release
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {early, limits1933}})
	slow, limited := w.cred("slow@x"), w.cred("limited@x")
	answered := make(chan error, 1)
	go func() { _, err := slow.Resolve(); answered <- err }()
	for w.count("x") < 1 {
		time.Sleep(time.Millisecond)
	}
	_, err := limited.Resolve()
	require.Equal(t, "cooling", outcome(err))
	close(release)
	require.NoError(t, <-answered)
	_, err = limited.Resolve()
	assert.Equal(t, "cooling", outcome(err))
	assert.Equal(t, 2, w.count("x"))
}

func TestAClockSetBackLeavesNoWaitLongerThanItsCeiling(t *testing.T) {
	const year = 365 * 24 * time.Hour
	ahead := worldStart.Add(year)
	for name, tc := range map[string]struct {
		state   cooldownState
		most    time.Duration
		records int
	}{
		"a limit":             {cooldownState{until: ahead.Add(time.Hour)}, cooldownCeiling + cooldownSlack, 1},
		"a limit on disk":     {cooldownState{until: ahead.Add(time.Hour), recorded: true}, cooldownCeiling + cooldownSlack, 1},
		"a wait after a miss": {cooldownState{until: worldStart, retryAt: ahead.Add(time.Minute), misses: 3}, cooldownLastRetry, 0},
		"another's probe":     {cooldownState{until: worldStart, probeExpires: ahead.Add(time.Second)}, cooldownProbeClaim, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {mints}})
			closeEndpoint(t, w.srv.URL+"/x", tc.state)
			for _, at := range []time.Duration{0, tc.most / 2, tc.most - time.Second} {
				w.elapsed.Store(int64(at))
				_, err := w.cred("a@x").Resolve()
				var cooling *CooldownError
				require.ErrorAs(t, err, &cooling, "at %s", at)
				require.False(t, cooling.NextTry.After(worldStart.Add(tc.most)), "at %s: next try %s", at, cooling.NextTry)
				require.Len(t, w.records(), tc.records, "a day's wait must have a record to delete")
			}
			w.elapsed.Store(int64(tc.most))
			_, err := w.cred("a@x").Resolve()
			require.NoError(t, err)
		})
	}
}

func TestAShorterWaitNeverReplacesALongerOne(t *testing.T) {
	u, err := url.Parse("https://idp.example/token")
	require.NoError(t, err)
	long, short := worldStart.Add(time.Hour), worldStart.Add(time.Minute)
	for _, tc := range []struct {
		name          string
		kept, restart bool
	}{
		{name: "in memory"},
		{name: "after a restart", kept: true, restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCooldownWorld(t, nil)
			if !tc.kept {
				tokenEndpoints.dir = ""
			}
			first, err := tokenEndpoints.admit(u)
			require.NoError(t, err)
			second, err := tokenEndpoints.admit(u)
			require.NoError(t, err)
			require.Error(t, tokenEndpoints.shut(first, long, http.StatusTooManyRequests))
			require.Error(t, tokenEndpoints.shut(second, short, http.StatusTooManyRequests))
			if tc.restart {
				w.restart()
			}
			var cooling *CooldownError
			require.ErrorAs(t, tokenEndpoints.check(u.String()), &cooling)
			assert.True(t, cooling.NextTry.Equal(long), "next try %s", cooling.NextTry)
		})
	}
}

func (w *cooldownWorld) records() []string {
	w.t.Helper()
	paths, err := filepath.Glob(filepath.Join(w.dir, "*"))
	require.NoError(w.t, err)
	return paths
}

func TestDeletingTheRecordEndsTheWait(t *testing.T) {
	deleteRecords := func(w *cooldownWorld) {
		require.Len(w.t, w.records(), 1)
		require.NoError(w.t, os.Remove(w.records()[0]))
	}
	for name, tc := range map[string]struct {
		before func(w *cooldownWorld)
		after  func(w *cooldownWorld)
		want   string
	}{
		"the record is deleted":          {after: deleteRecords, want: "token"},
		"the whole directory is deleted": {after: func(w *cooldownWorld) { require.NoError(w.t, os.RemoveAll(w.dir)) }, want: "token"},
		"a record another process wrote": {after: func(w *cooldownWorld) { w.restart(); w.wantCooling("b@x"); deleteRecords(w) }, want: "token"},
		"the record is still there":      {want: "cooling"},
		"the record was never written": {
			before: func(w *cooldownWorld) {
				tokenEndpoints.write = func(string, []byte) error { return errors.New("disk full") }
			},
			want: "cooling",
		},
		"the directory cannot be read": {
			after: func(w *cooldownWorld) {
				require.NoError(w.t, os.RemoveAll(w.dir))
				require.NoError(w.t, os.WriteFile(w.dir, nil, 0o600))
			},
			want: "cooling",
		},
		"between closing and writing": {
			before: func(w *cooldownWorld) {
				write := tokenEndpoints.write
				tokenEndpoints.write = func(path string, data []byte) error {
					w.wantCooling("b@x")
					return write(path, data)
				}
			},
			want: "cooling",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933, mints}})
			w.cred("b@x")
			if tc.before != nil {
				tc.before(w)
			}
			w.wantCooling("a@x")
			if tc.after != nil {
				tc.after(w)
			}
			_, err := w.cred("c@x").Resolve()
			assert.Equal(t, tc.want, outcome(err), "%v", err)
		})
	}
}

func (w *cooldownWorld) wantCooling(who string) {
	w.t.Helper()
	_, err := w.cred(who).Resolve()
	require.Equal(w.t, "cooling", outcome(err), "%s: %v", who, err)
}

func TestDeletingTheRecordEndsAWaitBetweenProbesToo(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933, breaks, mints}})
	w.wantCooling("a@x")
	w.elapsed.Store(int64(1933*time.Second + testSlack))
	_, err := w.cred("a@x").Resolve()
	require.Equal(t, "error", outcome(err))
	_, err = w.cred("b@x").Resolve()
	require.Equal(t, "unanswered", outcome(err))
	require.NoError(t, os.Remove(w.records()[0]))
	_, err = w.cred("b@x").Resolve()
	assert.NoError(t, err)
}

func TestAShorterLimitAfterADeletionStillHolds(t *testing.T) {
	for name, tc := range map[string]struct {
		left   time.Duration
		closer func(w *cooldownWorld)
	}{
		"met by this process":                       {0, func(w *cooldownWorld) { w.wantCooling("b@x") }},
		"met by this process, an older record left": {30 * time.Minute, func(w *cooldownWorld) { w.wantCooling("b@x") }},
		"met by another process": {0, func(w *cooldownWorld) {
			here := tokenEndpoints
			w.restart()
			w.wantCooling("b@x")
			tokenEndpoints = here
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933, unavailable}})
			w.wantCooling("a@x")
			newest := w.records()[0]
			if tc.left != 0 {
				_, err := tokenEndpoints.record(w.srv.URL+"/x", worldStart.Add(tc.left))
				require.NoError(t, err)
			}
			require.NoError(t, os.Remove(newest))
			tokenEndpoints.current(w.srv.URL+"/x", tokenEndpoints.held(w.srv.URL+"/x"))
			tc.closer(w)
			w.wantCooling("c@x")
			assert.Equal(t, 2, w.count("x"))
		})
	}
}

func TestADirectoryThatIsNotOursAloneIsNotTrusted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes and symlinks are unix")
	}
	for name, spoil := range map[string]func(t *testing.T, dir string){
		"others can enter": func(t *testing.T, dir string) { require.NoError(t, os.Chmod(dir, 0o750)) },
		"a symlink": func(t *testing.T, dir string) {
			require.NoError(t, os.Rename(dir, dir+".real"))
			require.NoError(t, os.Symlink(dir+".real", dir))
		},
		"a file": func(t *testing.T, dir string) {
			require.NoError(t, os.RemoveAll(dir))
			require.NoError(t, os.WriteFile(dir, nil, 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {mints, limits1933}})
			_, err := tokenEndpoints.record(w.srv.URL+"/x", worldStart.Add(time.Hour))
			require.NoError(t, err)
			spoil(t, w.dir)
			_, err = w.cred("a@x").Resolve()
			require.NoError(t, err, "a record there was believed")
			w.wantCooling("b@x")
			w.wantCooling("c@x")
			require.Equal(t, 2, w.count("x"), "memory holds what may not be written")
		})
	}
}

func TestARecordIsNeverWrittenThroughALink(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933, mints}})
	target := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(target, []byte("mine"), 0o600))
	require.NoError(t, os.MkdirAll(w.dir, 0o700))
	until := worldStart.Add(1933*time.Second + testSlack).Unix()
	require.NoError(t, os.Symlink(target, filepath.Join(w.dir, fmt.Sprintf("%s.%d", cooldownFile(w.srv.URL+"/x"), until))))
	w.wantCooling("a@x")
	w.wantCooling("b@x")
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "mine", string(got))
}

func TestALinkIsNotReadAsARecord(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {mints}})
	path, err := tokenEndpoints.record(w.srv.URL+"/x", worldStart.Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, os.Rename(path, path+".moved"))
	require.NoError(t, os.Symlink(path+".moved", path))
	_, err = w.cred("a@x").Resolve()
	assert.NoError(t, err)
}

func TestTwoProcessesMayWriteTheSameRecord(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933}})
	_, err := tokenEndpoints.record(w.srv.URL+"/x", worldStart.Add(1933*time.Second+testSlack))
	require.NoError(t, err)
	_, err = tokenEndpoints.record(w.srv.URL+"/x", worldStart.Add(1933*time.Second+testSlack))
	assert.NoError(t, err)
}

func TestOnlyRecordsAreEverRemoved(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {mints}})
	secs := func(d time.Duration) string { return fmt.Sprint(worldStart.Add(d).Unix()) }
	other := cooldownFile("https://other.example/token")
	files := map[string]bool{
		other + "." + secs(time.Hour):              true,
		other + "." + secs(48*time.Hour):           false,
		other + ".99999999999999999999999":         false,
		other + "." + secs(-7*24*time.Hour):        true,
		other + "." + secs(-7*24*time.Hour-1e9):    false,
		other + "." + secs(48*time.Hour) + ".note": true,
		other:                          true,
		"README." + secs(48*time.Hour): true,
	}
	require.NoError(t, os.MkdirAll(w.dir, 0o700))
	for name := range files {
		require.NoError(t, os.WriteFile(filepath.Join(w.dir, name), nil, 0o600))
	}
	_, err := w.cred("a@x").Resolve()
	require.NoError(t, err)
	for name, stays := range files {
		_, err := os.Lstat(filepath.Join(w.dir, name))
		assert.Equal(t, stays, err == nil, name)
	}
}

func TestTheLogNamesTheRecordToDelete(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933}})
	w.wantCooling("a@x")
	require.Len(t, w.records(), 1)
	assert.Contains(t, log.String(), "record="+w.records()[0])
}

func TestTheCooldownErrorNamesTheNextTryAndAsksForNoSignIn(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933}})
	_, err := w.cred("a@x").Resolve()
	assert.ErrorContains(t, err, w.srv.URL+"/x is rate limiting this host; next try at "+worldStart.Add(1933*time.Second+testSlack).Format("2006-01-02 15:04:05 MST"))
	_, signIn := SignInNeeded(err)
	assert.False(t, signIn)
}

func TestRetryAfterIsReadInFullUpToADay(t *testing.T) {
	for header, want := range map[string]struct {
		wait  time.Duration
		given bool
	}{
		"1933":                    {1933 * time.Second, true},
		" 7 ":                     {7 * time.Second, true},
		"86401":                   {24 * time.Hour, true},
		"99999999999999999999999": {24 * time.Hour, true},
		"0":                       {},
		"-5":                      {},
		"":                        {},
		"soon":                    {},
		worldStart.Add(1933 * time.Second).UTC().Format(http.TimeFormat): {1933 * time.Second, true},
		worldStart.Add(48 * time.Hour).UTC().Format(http.TimeFormat):     {24 * time.Hour, true},
		worldStart.Add(-time.Hour).UTC().Format(http.TimeFormat):         {},
	} {
		wait, given := retryAfter(header, worldStart)
		assert.Equal(t, want.given, given, header)
		if given {
			assert.Equal(t, want.wait, wait, header)
		}
	}
}

func TestOneEndpointHasOneKey(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Auth.Example.com:443/api/token": "https://auth.example.com/api/token",
		"https://auth.example.com/api/token?x=1": "https://auth.example.com/api/token",
		"https://auth.example.com:8443/api":      "https://auth.example.com:8443/api",
		"http://[::1]:80/token":                  "http://[::1]/token",
	} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Equal(t, want, cooldownKey(u))
	}
}

func closeEndpoint(t *testing.T, endpoint string, st cooldownState) {
	t.Helper()
	u, err := url.Parse(endpoint)
	require.NoError(t, err)
	tokenEndpoints.held(cooldownKey(u)).Store(&st)
}

func TestALoginStopsBeforeTheBrowserWhileTheEndpointCools(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"device": {mints}})
	const endpoint = "https://idp.example/token"
	closeEndpoint(t, endpoint, cooldownState{until: worldStart.Add(time.Hour)})

	opened := false
	_, err := loginPKCE(context.Background(), PKCEConfig{ProviderName: "p", ClientID: "c", AuthorizeURL: "https://idp.example/authorize", TokenURL: endpoint},
		func(string) { opened = true }, time.Second, quiet{})
	assert.Equal(t, "cooling", outcome(err), "%v", err)
	assert.False(t, opened)

	_, err = LoginDeviceCode(context.Background(), DeviceCodeConfig{ProviderName: "p", ClientID: "c", DeviceURL: w.srv.URL + "/device", TokenURL: endpoint}, quiet{})
	assert.Equal(t, "cooling", outcome(err), "%v", err)
	assert.Zero(t, w.count("device"))
}

func TestACodeExchangeWaitsOutAnotherCallersProbe(t *testing.T) {
	newCooldownWorld(t, nil)
	tokenEndpoints.now = time.Now
	p := newPKCEIdP(t)
	cfg := p.config(t)
	follow := p.browser(t, codeFor)
	var claimEnds time.Time
	_, err := loginPKCE(context.Background(), cfg, func(u string) {
		claimEnds = time.Now().Add(500 * time.Millisecond)
		closeEndpoint(t, cfg.TokenURL, cooldownState{until: time.Now().Add(-time.Second), probeExpires: claimEnds})
		follow(u)
	}, 5*time.Second, quiet{})
	require.NoError(t, err)
	assert.False(t, time.Now().Before(claimEnds), "the exchange left while another caller held the probe")
}

func TestThePastedCodeLoginMindsTheCooldown(t *testing.T) {
	for name, tc := range map[string]struct {
		before, atPaste func(now time.Time) cooldownState
		want            string
		asked           bool
		exchanges       int
	}{
		"closed before it starts": {
			before: func(now time.Time) cooldownState { return cooldownState{until: now.Add(time.Hour)} },
			want:   "cooling",
		},
		"another caller probes when the code is pasted": {
			atPaste: func(now time.Time) cooldownState {
				return cooldownState{until: now.Add(-time.Second), probeExpires: now.Add(300 * time.Millisecond)}
			},
			want: "token", asked: true, exchanges: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			newCooldownWorld(t, nil)
			tokenEndpoints.now = time.Now
			f := newFakeTokenEndpoint(t)
			if tc.before != nil {
				closeEndpoint(t, f.config().TokenURL, tc.before(time.Now()))
			}
			asked := false
			err := Login(context.Background(), fakeHushAgent(t, `{"ok":true}`), f.config(), &pasteConsole{paste: func(q url.Values) string {
				asked = true
				closeEndpoint(t, f.config().TokenURL, tc.atPaste(time.Now()))
				return "the-code#" + q.Get("state")
			}})
			assert.Equal(t, tc.want, outcome(err), "%v", err)
			assert.Equal(t, tc.asked, asked)
			assert.Len(t, f.exchanges(), tc.exchanges)
		})
	}
}

func TestADevicePollThatIsLimitedClosesTheEndpointForEveryone(t *testing.T) {
	w := newCooldownWorld(t, map[string][]tokenAnswer{"x": {limits1933}})
	_, _, err := pollDeviceToken(context.Background(), DeviceCodeConfig{ClientID: "c", TokenURL: w.srv.URL + "/x"}, "code", time.Second)
	assert.Equal(t, "cooling", outcome(err), "%v", err)
	_, err = w.cred("a@x").Resolve()
	assert.Equal(t, "cooling", outcome(err))
	assert.Equal(t, 1, w.count("x"))
}

func TestAConfidentialLoginServesItsLiveTokenThroughACooldown(t *testing.T) {
	newCooldownWorld(t, nil)
	closeEndpoint(t, "https://issuer.example/token", cooldownState{until: worldStart.Add(time.Hour)})
	stateDir := t.TempDir()
	o := &OAuth{Hush: fakeSealingHush(t), Name: "gw", StateDir: stateDir}
	path, err := confidentialPath(stateDir, "gw")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	writeConfidential(t, path, "live")
	_, _, err = o.tryResolveConfidential()
	require.NoError(t, err)

	o.conf.issuedAt = time.Now().Add(-time.Hour)
	o.conf.expiresAt = time.Now().Add(tokenSkew / 2)
	tok, _, err := o.tryResolveConfidential()
	require.NoError(t, err)
	assert.Equal(t, "live", tok)

	o.conf.expiresAt = time.Now()
	_, _, err = o.tryResolveConfidential()
	assert.Equal(t, "cooling", outcome(err), "%v", err)
}

// Every request that leaves this package is listed here, so a new way to reach
// a token endpoint cannot go around the cooldown unnoticed.
func TestEveryTokenRequestGoesThroughTheCooldown(t *testing.T) {
	outside := map[string]string{
		"cooldown.go":   "the cooldown itself",
		"credsocket.go": "the local credential socket",
		"device.go":     "the device authorization endpoint",
		"meta.go":       "an API key mint, not a token endpoint",
		"oidc.go":       "discovery",
	}
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	sends := map[string]int{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
		require.NoError(t, err)
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if ok && (sel.Sel.Name == "Do" || sel.Sel.Name == "PostForm" || sel.Sel.Name == "Post" || sel.Sel.Name == "RoundTrip") {
				if once, ok := sel.X.(*ast.SelectorExpr); !ok || !strings.HasSuffix(once.Sel.Name, "Once") {
					sends[name]++
				}
			}
			return true
		})
	}
	for name, n := range sends {
		assert.Contains(t, outside, name, "%s sends %d requests outside tokenEndpoints", name, n)
		assert.Equal(t, 1, n, "%s sends once outside tokenEndpoints", name)
	}
}
