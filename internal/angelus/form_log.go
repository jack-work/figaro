package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
)

type formLogger interface {
	FormLog(id string, q store.FormLogQuery) (store.FormLogPage, error)
}

func (h *handlers) formLog(ctx context.Context, params json.RawMessage) (any, error) {
	var req rpc.FormLogRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, fmt.Errorf("%s: parse params: %w", rpc.MethodFormLog, err)
	}
	if isCatalogID(req.FigaroID) || isCallerFormID(req.FigaroID) || isNavFormID(req.FigaroID) {
		return nil, fmt.Errorf("%s: %s is computed, not stored; it keeps no history", rpc.MethodFormLog, req.FigaroID)
	}
	if err := rpc.ValidateAriaID(req.FigaroID); err != nil {
		return nil, err
	}
	fl, ok := h.angelus.Backend.(formLogger)
	if !ok {
		return nil, fmt.Errorf("%s: this store keeps no form history", rpc.MethodFormLog)
	}
	since, err := ParseSince(req.Since, time.Now())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rpc.MethodFormLog, err)
	}
	page, err := fl.FormLog(req.FigaroID, store.FormLogQuery{
		Keys: req.Key, After: req.After, Until: req.Until, Since: since, Limit: req.Limit, Tail: req.Tail,
	})
	if err != nil {
		return nil, err
	}
	resp := FormLogResponseOf(page)
	h.hideUnreadableWriters(ctx, &resp)
	return resp, nil
}

func (h *handlers) hideUnreadableWriters(ctx context.Context, resp *rpc.FormLogResponse) {
	seen := map[string]bool{}
	may := func(id string) bool {
		ok, done := seen[id]
		if !done {
			ok = h.allowed(ctx, rpc.VerbRead, authz.Aria(id)) == nil || h.allowed(ctx, rpc.VerbList, authz.Aria(id)) == nil
			seen[id] = ok
		}
		return ok
	}
	for i := range resp.Records {
		by := &resp.Records[i].By
		if by.Aria != "" && !may(by.Aria) {
			by.Aria = ""
		}
		var roles []rpc.FormLogRole
		for _, role := range by.Roles {
			if may(role.ID) {
				roles = append(roles, role)
			}
		}
		by.Roles = roles
	}
}

func FormLogResponseOf(page store.FormLogPage) rpc.FormLogResponse {
	out := rpc.FormLogResponse{Head: page.Head, Floor: page.Floor, More: page.More, Records: make([]rpc.FormLogRecord, len(page.Records))}
	for i, r := range page.Records {
		rec := rpc.FormLogRecord{Version: r.Version, Merged: r.Merged, Patch: r.Patch, By: rpc.FormLogWriter{
			Principal: r.Origin.Principal, Aria: r.Origin.Aria, Client: r.Origin.Client, Seq: r.Origin.Seq,
		}}
		if !r.At.IsZero() {
			rec.At = r.At.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		for _, role := range r.Roles {
			rec.By.Roles = append(rec.By.Roles, rpc.FormLogRole{ID: role.ID, Name: role.Name})
		}
		out.Records[i] = rec
	}
	return out
}

func ParseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, err := store.ParseAge(s); err == nil {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("since %q: want RFC 3339, a duration like 6h, or days like 30d", s)
}
