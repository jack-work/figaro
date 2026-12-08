package angelus_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/provider"
)

const canonicalTracePolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.prompter]
permissions = ["send:*", "read:*", "listen:*", "set:*"]

[[bind]]
role = "owner"
principals = ["user:SELF"]

[[bind]]
role = "prompter"
principals = ["user:guest"]
`

const guestsTrace = "4bf92f3577b34da6a3ce929d0e0e4736"

type quaTraceRig struct {
	r      grantRig
	p      *traceRecorder
	aria   string
	ttlNow func() string
}

func newQuaTraceRig(t *testing.T) quaTraceRig {
	t.Helper()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	p := &traceRecorder{traces: make(chan trace.TraceID, 1)}
	r := newRigProviding(t, canonicalTracePolicy, "", func(string, provider.Knobs) (provider.Provider, error) { return p, nil })
	resp, err := r.create(asOwner(), "long-lived")
	if err != nil {
		t.Fatal(err)
	}
	return quaTraceRig{r: r, p: p, aria: resp.FigaroID, ttlNow: func() string {
		s, _ := r.backend.FormState(resp.FigaroID)
		v, _ := s.Get("system.ttl")
		return string(v)
	}}
}

func setPatch(t *testing.T, key, value string) string {
	t.Helper()
	b, err := json.Marshal(rpc.FormInput{Patch: ptr(form.Build(form.Snapshot{}, map[string]json.RawMessage{key: json.RawMessage(value)}, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ptr[T any](v T) *T { return &v }

func (q quaTraceRig) qua(ctx context.Context, body string) error {
	raw := `{"figaro_id":"` + q.aria + `","text":"hi",` + body + `}`
	_, err := q.r.h[rpc.MethodQua](ctx, json.RawMessage(raw))
	return err
}

func (q quaTraceRig) restoreTTL(t *testing.T, held string) {
	t.Helper()
	req := rpc.SetRequest{Patch: form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.ttl": json.RawMessage(held)}, nil)}
	if _, err := q.r.h[rpc.MethodSet](asOwner(), withAria(t, q.aria, req)); err != nil {
		t.Fatal(err)
	}
}

func (q quaTraceRig) turnTrace(t *testing.T) trace.TraceID {
	t.Helper()
	select {
	case got := <-q.p.traces:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never reached the provider")
	}
	return trace.TraceID{}
}

// The guard must judge the bytes the hub commits. A guest's traceparent is
// dropped, and dropping it must not reorder a duplicated form so that the
// hub reads the patch the guard never saw (Inspector probe, v0.102.7).
func TestAGuestsTraceparentCannotFlipWhichFormPatchLands(t *testing.T) {
	q := newQuaTraceRig(t)
	held := q.ttlNow()
	if held == "" {
		t.Fatal("the rig's aria carries no ttl")
	}
	tp := `"traceparent":"00-` + guestsTrace + `-00f067aa0ba902b7-01",`
	evil := setPatch(t, "system.ttl", `"999h"`)
	safe := setPatch(t, "system.ttl", held)
	for name, body := range map[string]string{
		"form evil, FORM safe": tp + `"form":` + evil + `,"FORM":` + safe,
		"FORM safe, form evil": tp + `"FORM":` + safe + `,"form":` + evil,
		"form safe, FORM evil": tp + `"form":` + safe + `,"FORM":` + evil,
		"FORM evil, form safe": tp + `"FORM":` + evil + `,"form":` + safe,
		"fOrM evil, form safe": tp + `"fOrM":` + evil + `,"form":` + safe,
		"form safe, fOrM evil": tp + `"form":` + safe + `,"fOrM":` + evil,
		"fOrM safe, form evil": tp + `"fOrM":` + safe + `,"form":` + evil,
		"form evil, fOrM safe": tp + `"form":` + evil + `,"fOrM":` + safe,
		"folded traceparent":   `"TRACEPARENT":"00-` + guestsTrace + `-00f067aa0ba902b7-01","form":` + evil + `,"FORM":` + safe,
	} {
		err := q.qua(as("user", "guest"), body)
		if err == nil {
			q.turnTrace(t)
		}
		if got := q.ttlNow(); got != held {
			t.Errorf("%s: the guest moved the owner-held ttl to %s (err=%v)", name, got, err)
			q.restoreTTL(t, held)
		}
	}
}

func TestAGuestsAllowedPatchStillLandsWithItsTraceparentDropped(t *testing.T) {
	q := newQuaTraceRig(t)
	tp := `"traceparent":"00-` + guestsTrace + `-00f067aa0ba902b7-01",`
	if err := q.qua(as("user", "guest"), tp+`"form":`+setPatch(t, "mantra", `"guest was here"`)); err != nil {
		t.Fatalf("an allowed patch from a guest: %v", err)
	}
	if got := q.turnTrace(t); got.String() == guestsTrace || !got.IsValid() {
		t.Fatalf("the guest's turn ran in %s; it must start its own trace", got)
	}
	s, _ := q.r.backend.FormState(q.aria)
	if v, _ := s.Get("mantra"); string(v) != `"guest was here"` {
		t.Fatalf("mantra = %s, want the guest's patch", v)
	}
}

func TestTheOwnersTraceparentSurvivesBesideAFormPatch(t *testing.T) {
	q := newQuaTraceRig(t)
	tp := `"traceparent":"00-` + guestsTrace + `-00f067aa0ba902b7-01",`
	if err := q.qua(asOwner(), tp+`"form":`+setPatch(t, "mantra", `"owner"`)); err != nil {
		t.Fatal(err)
	}
	if got := q.turnTrace(t); got.String() != guestsTrace {
		t.Fatalf("the owner's turn ran in %s, want %s", got, guestsTrace)
	}
}
