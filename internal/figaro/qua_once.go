package figaro

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/rpc"
)

const (
	quaIDPrefix  = "id:"
	quaIDWindow  = 24 * time.Hour
	quaIDEntries = 1024
)

type takenQua struct {
	settled chan struct{}
	got     LogAppend
}

func settledQua(got LogAppend) *takenQua {
	t := &takenQua{settled: make(chan struct{}), got: got}
	close(t.settled)
	return t
}

func quaKey(req rpc.QuaRequest, principal string) (string, error) {
	if req.ID == "" {
		return acceptKey(), nil
	}
	if len(req.ID) > rpc.MaxQuaID {
		return "", fmt.Errorf("a message id has at most %d bytes, this one has %d", rpc.MaxQuaID, len(req.ID))
	}
	sum := sha256.Sum256([]byte(principal + "\x00" + req.ID))
	return quaIDPrefix + hex.EncodeToString(sum[:16]), nil
}

func (a *Agent) claimQua(ctx context.Context, key string) (claim *takenQua, before LogAppend, repeated bool, err error) {
	if !strings.HasPrefix(key, quaIDPrefix) {
		return nil, LogAppend{}, false, nil
	}
	for {
		a.takenMu.Lock()
		if a.taken == nil {
			a.taken = a.quasTakenBefore()
		}
		t, known := a.taken[key]
		if !known {
			t = &takenQua{settled: make(chan struct{})}
			a.taken[key] = t
			a.takenMu.Unlock()
			return t, LogAppend{}, false, nil
		}
		a.takenMu.Unlock()
		select {
		case <-t.settled:
		case <-ctx.Done():
			return nil, LogAppend{}, false, ctx.Err()
		}
		a.takenMu.Lock()
		still := a.taken[key] == t
		a.takenMu.Unlock()
		if still {
			return nil, t.got, true, nil
		}
	}
}

func (a *Agent) settleQua(key string, claim *takenQua, got LogAppend, took bool) {
	if claim == nil {
		return
	}
	a.takenMu.Lock()
	if !took {
		delete(a.taken, key)
	}
	claim.got = got
	a.takenMu.Unlock()
	close(claim.settled)
}

func (a *Agent) quasTakenBefore() map[string]*takenQua {
	taken := map[string]*takenQua{}
	if a.spool != nil {
		_, f, err := a.spool.read(a.id)
		if err != nil {
			slog.Error("spool unreadable; a repeated message in it is not recognized", "aria", a.id, "err", err)
		}
		for _, k := range f.keys() {
			if strings.HasPrefix(k, quaIDPrefix) {
				taken[k] = settledQua(LogAppend{})
			}
		}
	}
	for k, got := range a.quasLanded() {
		taken[k] = settledQua(got)
	}
	return taken
}

func (a *Agent) quasLanded() map[string]LogAppend {
	landed := map[string]LogAppend{}
	oldest := time.Now().Add(-quaIDWindow).UnixMilli()
	before := ^uint64(0)
	for read := 0; read < quaIDEntries; {
		page, _ := a.figLog.ReadPage(0, before, 64)
		if len(page) == 0 {
			return landed
		}
		read += len(page)
		for i := len(page) - 1; i >= 0; i-- {
			m := page[i].Payload
			if m.Timestamp != 0 && m.Timestamp < oldest {
				return landed
			}
			for _, k := range m.Accepted {
				if strings.HasPrefix(k, quaIDPrefix) {
					landed[k] = LogAppend{LT: page[i].LT}
				}
			}
		}
		if page[0].LT == 0 {
			return landed
		}
		before = page[0].LT
	}
	return landed
}

func (f spoolFile) keys() []string {
	var out []string
	for _, p := range f.Queued {
		out = append(out, p.Keys...)
	}
	for _, h := range f.Held {
		out = append(out, h.Key)
	}
	return out
}
