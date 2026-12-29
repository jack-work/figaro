package figaro

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/provider"
)

type FailureCategory string

const (
	FailureRateLimited   FailureCategory = "rate_limited"
	FailureAuth          FailureCategory = "auth"
	FailureProviderError FailureCategory = "provider_error"
	FailureTimeout       FailureCategory = "timeout"
	FailureRefused       FailureCategory = "refused"
	FailureOther         FailureCategory = "other"
)

func failureCategory(fault error) FailureCategory {
	if fault == nil {
		return FailureOther
	}
	var limited *provider.RateLimited
	var late *provider.FirstByteTimeoutError
	var completion *provider.CompletionFault
	var cooling *auth.CooldownError
	var unrenewed *auth.RenewalError
	var answered interface{ HTTPStatus() int }
	status := 0
	if errors.As(fault, &answered) {
		status = answered.HTTPStatus()
	}
	switch {
	case errors.As(fault, &limited), errors.As(fault, &cooling), status == http.StatusTooManyRequests:
		return FailureRateLimited
	case errors.As(fault, &late), errors.Is(fault, context.DeadlineExceeded):
		return FailureTimeout
	case errors.As(fault, &completion) && (completion.Wire == "refusal" || completion.Wire == "content_filter"):
		return FailureRefused
	case errors.As(fault, &unrenewed), status == http.StatusUnauthorized:
		return FailureAuth
	}
	if _, ok := auth.SignInNeeded(fault); ok {
		return FailureAuth
	}
	return FailureProviderError
}

func failedReason(reason string) (string, bool) {
	rest, ok := strings.CutPrefix(reason, "error:")
	return strings.TrimSpace(rest), ok
}

func (a *Agent) recordFailure(reason string) {
	if a.form == nil || a.backend == nil {
		return
	}
	snap := a.form.Snapshot()
	var patch form.Patch
	if why, failed := failedReason(reason); failed {
		set := map[string]json.RawMessage{}
		for k, v := range map[string]any{
			form.FailureReasonKey:   why,
			form.FailureCategoryKey: failureCategory(a.turnFault),
			form.FailureTurnKey:     a.turnID.Load(),
			form.FailureAtKey:       time.Now().UnixMilli(),
		} {
			set[k], _ = json.Marshal(v)
		}
		patch = form.RuntimeSet(snap, set)
	} else {
		patch = form.Build(snap, nil, presentOf(snap, form.RuntimeDrops(form.FailureKeys...)))
	}
	if patch.IsIdentity() {
		return
	}
	if _, err := a.backend.ApplyFormPrivileged(a.id, patch); err != nil {
		slog.Error("record turn failure", "aria", a.id, "err", err)
		return
	}
	a.form.Apply(patch)
}

type FailureNotice struct {
	To, From  string
	Principal string
	Text      string
}

func failureNoticeText(from string, turn uint64, category FailureCategory) string {
	return fmt.Sprintf("figaro %s: turn %d failed (%s). The reason is in %s on its form.", from, turn, category, form.FailureReasonKey)
}

func (a *Agent) tellSenders(reason string) {
	if _, failed := failedReason(reason); !failed || a.tellFailure == nil {
		return
	}
	senders := a.turnSenders
	a.turnSenders = nil
	text := failureNoticeText(a.id, a.turnID.Load(), failureCategory(a.turnFault))
	told := map[string]bool{}
	for _, seg := range senders {
		to := seg.sender
		if seg.notice || to == a.id || told[to] || !figaroSender(to) {
			continue
		}
		told[to] = true
		a.tellFailure(FailureNotice{To: to, From: a.id, Principal: seg.principal, Text: text})
	}
}

func failureNoticeEvent(from, text string) event {
	return event{
		typ:      eventUserPrompt,
		text:     text,
		segments: []promptSegment{{sender: from, text: text, notice: true}},
	}
}

func (a *Agent) SubmitFailureNotice(from, text string) error {
	if !a.inbox.Send(failureNoticeEvent(from, text)) {
		return ErrStopping
	}
	if !a.turnActive() {
		a.publishRuntime(rpc.RuntimeAccepted, "")
	}
	return nil
}

func figaroSender(sender string) bool {
	return !strings.HasPrefix(sender, "@") && len(sender) >= rpc.OldIDLen && rpc.IsHexID(sender)
}

func presentOf(snap form.Snapshot, keys []string) []string {
	var out []string
	for _, k := range keys {
		if snap.Has(k) {
			out = append(out, k)
		}
	}
	return out
}
