package wirelog

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type headerTripper struct{ header http.Header }

func (h headerTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: h.header.Clone(), Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func quotaHeaders() http.Header {
	h := http.Header{}
	h.Set("x-quota-snapshot-premium_models", "ent=300&ov=1.5&ovPerm=true&rem=42.25&rst=2027-01-01T00%3A00%3A00Z")
	h.Set("x-quota-snapshot-premium_interactions", "ent=-1&ov=0.0&ovPerm=false&rem=100&rst=2027-01-01")
	h.Set("x-quota-snapshot-chat", "ent=abc&ov=NaN&ovPerm=maybe&rem=17.5&rst=next%20tuesday")
	h.Set("x-quota-snapshot-completions", "ent=5&rem=1")
	h.Set("Authorization", "token secret-session")
	return h
}

func requestEventAttrs(t *testing.T, rawURL string) map[string]attribute.Value {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	ctx, span := tp.Tracer("t").Start(context.Background(), "round")

	tr := &Transport{Inner: headerTripper{header: quotaHeaders()}}
	req, _ := http.NewRequestWithContext(ctx, "POST", rawURL, strings.NewReader("{}"))
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	span.End()

	got := map[string]attribute.Value{}
	for _, e := range rec.Ended()[0].Events() {
		if e.Name != "http.request" {
			continue
		}
		for _, kv := range e.Attributes {
			got[string(kv.Key)] = kv.Value
		}
	}
	return got
}

// The quota snapshot headers on a Copilot chat response become typed
// attributes; malformed fields and unknown scopes are dropped, never raw.
func TestCopilotQuotaHeadersBecomeEventAttributes(t *testing.T) {
	got := requestEventAttrs(t, "https://api.enterprise.githubcopilot.com/chat/completions")

	want := map[string]attribute.Value{
		"http.quota.premium_models.ent":          attribute.Int64Value(300),
		"http.quota.premium_models.rem":          attribute.Float64Value(42.25),
		"http.quota.premium_models.ov":           attribute.Float64Value(1.5),
		"http.quota.premium_models.ovPerm":       attribute.BoolValue(true),
		"http.quota.premium_models.rst":          attribute.StringValue("2027-01-01T00:00:00Z"),
		"http.quota.premium_interactions.ent":    attribute.Int64Value(-1),
		"http.quota.premium_interactions.rem":    attribute.Float64Value(100),
		"http.quota.premium_interactions.ov":     attribute.Float64Value(0),
		"http.quota.premium_interactions.ovPerm": attribute.BoolValue(false),
		"http.quota.premium_interactions.rst":    attribute.StringValue("2027-01-01"),
		"http.quota.chat.rem":                    attribute.Float64Value(17.5),
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k].Emit(), v.Emit())
		}
	}
	quota := 0
	for k, v := range got {
		if strings.HasPrefix(k, "http.quota.") {
			quota++
			if _, ok := want[k]; !ok {
				t.Errorf("unexpected %s = %v", k, v.Emit())
			}
		}
		if strings.Contains(v.Emit(), "secret-session") || strings.Contains(v.Emit(), "tuesday") {
			t.Errorf("%s leaked a raw value: %s", k, v.Emit())
		}
	}
	if quota != len(want) {
		t.Errorf("quota attrs = %d, want %d", quota, len(want))
	}
}

func TestNonCopilotResponseGainsNoQuotaAttributes(t *testing.T) {
	got := requestEventAttrs(t, "https://api.anthropic.com/v1/messages")
	if len(got) == 0 {
		t.Fatal("no http.request event recorded")
	}
	for k := range got {
		if strings.HasPrefix(k, "http.quota.") {
			t.Errorf("non-Copilot response carries %s", k)
		}
	}
}
