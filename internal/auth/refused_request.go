package auth

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	refusedFirstHold = time.Hour
	refusedLastHold  = 8 * time.Hour
	refusedForget    = 24 * time.Hour
)

type refusedRequest struct {
	status int
	hold   time.Duration
	until  time.Time
}

type refusedRequests struct {
	mu    sync.Mutex
	byKey map[[sha256.Size]byte]refusedRequest
}

var refusedTokens = &refusedRequests{byKey: map[[sha256.Size]byte]refusedRequest{}}

func requestKey(endpoint string, form url.Values, authorization string) [sha256.Size]byte {
	return sha256.Sum256([]byte(endpoint + "\x00" + form.Encode() + "\x00" + authorization))
}

func (r *refusedRequests) held(key [sha256.Size]byte, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	was, refused := r.byKey[key]
	if !refused || !now.Before(was.until) {
		return nil
	}
	return fmt.Errorf("the token endpoint refused this credential (HTTP %d); the same one is not sent again before %s, a changed one is sent at once",
		was.status, was.until.Format("2006-01-02 15:04:05 MST"))
}

func (r *refusedRequests) answered(key [sha256.Size]byte, status int, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if status == http.StatusOK {
		delete(r.byKey, key)
		return
	}
	if status != http.StatusBadRequest && status != http.StatusUnauthorized {
		return
	}
	for k, was := range r.byKey {
		if now.Sub(was.until) > refusedForget {
			delete(r.byKey, k)
		}
	}
	hold := refusedFirstHold
	if was, again := r.byKey[key]; again {
		hold = min(2*was.hold, refusedLastHold)
	}
	r.byKey[key] = refusedRequest{status: status, hold: hold, until: now.Add(hold)}
}
