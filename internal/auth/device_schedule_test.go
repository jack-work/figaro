package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memoryIdP func(*http.Request) (*http.Response, error)

func (f memoryIdP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answerInMemory(t *testing.T, idp memoryIdP) {
	t.Helper()
	transport, client, cooldowns := http.DefaultTransport, oidcHTTP, tokenEndpoints
	http.DefaultTransport, oidcHTTP, tokenEndpoints = idp, &http.Client{Transport: idp}, newTokenCooldown("")
	tokenEndpoints.slack = func() time.Duration { return testSlack }
	t.Cleanup(func() { http.DefaultTransport, oidcHTTP, tokenEndpoints = transport, client, cooldowns })
}

func inMemory(r *http.Request, a tokenAnswer) *http.Response {
	h := http.Header{}
	if a.retryAfter != "" {
		h.Set("Retry-After", a.retryAfter)
	}
	if a.location != "" {
		h.Set("Location", a.location)
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}
}

type notes struct {
	quiet
	said []string
}

func (n *notes) Note(s string) { n.said = append(n.said, s) }

func secondsFrom(first, step, last int) []int {
	var out []int
	for s := first; s <= last; s += step {
		out = append(out, s)
	}
	return out
}

// Nobody approving is the case that matters: a forgotten sign-in must cost the
// token endpoint few requests and end by itself.
func TestADeviceSignInPollsSlowlyAndStopsByItself(t *testing.T) {
	refused := func(body string) tokenAnswer { return tokenAnswer{status: http.StatusBadRequest, body: body} }
	var (
		pending  = refused(`{"error":"authorization_pending"}`)
		slowDown = refused(`{"error":"slow_down"}`)
		approved = tokenAnswer{status: http.StatusOK, body: `{"access_token":"granted"}`}
		hangs    = tokenAnswer{drop: true}
	)
	tooMany := func(wait string) tokenAnswer {
		return tokenAnswer{status: http.StatusTooManyRequests, retryAfter: wait}
	}
	const mostRequests = 21
	full := append([]int{10, 20}, secondsFrom(40, 30, 580)...)
	require.Len(t, full, mostRequests)

	for name, tc := range map[string]struct {
		interval, expiresIn int
		answers             []tokenAnswer
		cancelAt, lastTakes int
		polls               []int
		ends                int
		want                string
		left                []int
	}{
		"nobody approves": {
			interval: 5, expiresIn: 1800, answers: []tokenAnswer{pending},
			polls: full, ends: 580, want: "stopped", left: []int{10, 9, 8, 7, 6, 5, 4, 3, 2, 1},
		},
		"the code names no end": {
			answers: []tokenAnswer{pending},
			polls:   full, ends: 580, want: "stopped", left: []int{10, 9, 8, 7, 6, 5, 4, 3, 2, 1},
		},
		"the code ends sooner": {
			interval: 5, expiresIn: 120, answers: []tokenAnswer{pending},
			polls: []int{10, 20, 40, 70, 100}, ends: 100, want: "stopped", left: []int{2, 1},
		},
		"the server wants 25 s between requests": {
			interval: 25, expiresIn: 120, answers: []tokenAnswer{pending},
			polls: []int{25, 50, 75, 105}, ends: 105, want: "stopped", left: []int{2, 1},
		},
		"no request leaves at the very end": {
			interval: 60, expiresIn: 180, answers: []tokenAnswer{pending},
			polls: []int{60, 120}, ends: 120, want: "stopped", left: []int{3, 2, 1},
		},
		"slow_down adds 5 s to the wait just made": {
			interval: 5, expiresIn: 60, answers: []tokenAnswer{slowDown, pending},
			polls: []int{10, 25, 45}, ends: 45, want: "stopped", left: []int{1},
		},
		"slow_down lasts": {
			interval: 5, expiresIn: 180, answers: []tokenAnswer{pending, pending, pending, slowDown, pending},
			polls: []int{10, 20, 40, 70, 105, 140, 175}, ends: 175, want: "stopped", left: []int{3, 2, 1},
		},
		"slow_down names a longer interval": {
			interval: 5, expiresIn: 120, answers: []tokenAnswer{refused(`{"error":"slow_down","interval":45}`), pending},
			polls: []int{10, 55, 100}, ends: 100, want: "stopped", left: []int{2, 1},
		},
		"slow_down names a shorter interval": {
			interval: 5, expiresIn: 60, answers: []tokenAnswer{refused(`{"error":"slow_down","interval":1}`), pending},
			polls: []int{10, 25, 45}, ends: 45, want: "stopped", left: []int{1},
		},
		"a rate limit is waited out": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{tooMany("60"), pending, approved},
			polls: []int{10, 75, 95}, ends: 95, want: "token", left: []int{10, 9},
		},
		"a rate limit longer than the sign-in ends it": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{tooMany("1933")},
			polls: []int{10}, ends: 10, want: "cooling", left: []int{10},
		},
		"approved": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{pending, pending, approved},
			polls: []int{10, 20, 40}, ends: 40, want: "token", left: []int{10},
		},
		"denied": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{refused(`{"error":"access_denied"}`)},
			polls: []int{10}, ends: 10, want: "error", left: []int{10},
		},
		"the server ends the code": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{pending, refused(`{"error":"expired_token"}`)},
			polls: []int{10, 20}, ends: 20, want: "stopped", left: []int{10},
		},
		"a request that hangs is given up after 15 s and slows the next": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{hangs, approved},
			polls: []int{10, 40}, ends: 40, want: "token", left: []int{10},
		},
		"a request that hangs at the end is given up after its 15 s": {
			interval: 5, expiresIn: 50, answers: []tokenAnswer{hangs},
			polls: []int{10, 40}, ends: 55, want: "stopped", left: []int{1},
		},
		"an approval that is on its way when the time is up counts": {
			interval: 5, expiresIn: 42, answers: []tokenAnswer{pending, pending, approved}, lastTakes: 5,
			polls: []int{10, 20, 40}, ends: 45, want: "token", left: []int{1},
		},
		"cancelled between requests": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{pending}, cancelAt: 15,
			polls: []int{10}, ends: 15, want: "cancelled", left: []int{10},
		},
		"cancelled while a request hangs": {
			interval: 5, expiresIn: 600, answers: []tokenAnswer{hangs}, cancelAt: 15,
			polls: []int{10}, ends: 15, want: "cancelled", left: []int{10},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				since := func() int { return int(time.Since(start) / time.Second) }
				var polls []int
				answerInMemory(t, func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/device" {
						return inMemory(r, tokenAnswer{status: http.StatusOK, body: fmt.Sprintf(
							`{"device_code":"dc","user_code":"ABCD","verification_uri":"https://idp.example/go","interval":%d,"expires_in":%d}`, tc.interval, tc.expiresIn)}), nil
					}
					a := tc.answers[min(len(polls), len(tc.answers)-1)]
					polls = append(polls, since())
					if a.drop {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					if tc.lastTakes > 0 && len(polls) == len(tc.answers) {
						select {
						case <-r.Context().Done():
							return nil, r.Context().Err()
						case <-time.After(time.Duration(tc.lastTakes) * time.Second):
						}
					}
					return inMemory(r, a), nil
				})
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tc.cancelAt > 0 {
					time.AfterFunc(time.Duration(tc.cancelAt)*time.Second, cancel)
				}
				console := &notes{}
				_, err := LoginDeviceCode(ctx, DeviceCodeConfig{ProviderName: "p", ClientID: "c", DeviceURL: "https://idp.example/device", TokenURL: "https://idp.example/token"}, console)

				got := outcome(err)
				switch {
				case errors.Is(err, errDeviceSignInStopped):
					got = "stopped"
					assert.Equal(t, "the sign-in was not approved in time and has stopped; start it again to get a new code", err.Error())
				case errors.Is(err, context.Canceled):
					got = "cancelled"
				}
				assert.Equal(t, tc.want, got, "%v", err)
				assert.Equal(t, tc.polls, polls)
				assert.Equal(t, tc.ends, since())

				life := deviceSignInLimit
				if tc.expiresIn > 0 {
					life = min(life, time.Duration(tc.expiresIn)*time.Second)
				}
				want := []string{fmt.Sprintf("Waiting for approval: %d min left, stops by itself at %s at the latest", tc.left[0], start.Add(life).Format("15:04"))}
				for _, left := range tc.left[1:] {
					want = append(want, fmt.Sprintf("Still waiting for approval: %d min left", left))
				}
				var said []string
				for _, s := range console.said {
					if strings.Contains(s, "min left") {
						said = append(said, s)
					}
				}
				assert.Equal(t, want, said)
			})
		})
	}
}
