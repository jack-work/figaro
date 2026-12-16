package meta

import (
	"testing"

	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/provider/routed"
	"github.com/jack-work/figaro/internal/store"
)

type key string

func (k key) Resolve() (string, error) { return string(k), nil }
func (key) Invalidate(string) error    { return nil }

// Meta answers /v1/v1/messages with an empty body. Checked live:
// /v1/messages, /v1/responses and /v1/chat/completions all serve Wonder.
func TestEndpointsLandOnMetasPaths(t *testing.T) {
	spec := Spec()
	spec.OpenPresent = func() provider.PresentForm { return store.NewPresentForm() }
	p, err := routed.New(spec, provider.Knobs{}, key("k"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for tr, want := range map[routed.Transport]string{
		routed.Messages:  "https://api.meta.ai/v1/messages",
		routed.Responses: "https://api.meta.ai/v1/responses",
		routed.Chat:      "https://api.meta.ai/v1/chat/completions",
	} {
		if got := p.Endpoint(tr); got != want {
			t.Errorf("%s: %s, want %s", tr, got, want)
		}
	}
}
