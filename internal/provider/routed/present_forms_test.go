package routed

import (
	"strings"
	"time"

	apimodels "github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

func testPresent() provider.PresentForm { return store.NewPresentForm() }

func newTested(spec Spec, knobs provider.Knobs, resolver auth.TokenResolver, translators Translators) (*Provider, error) {
	if spec.OpenPresent == nil {
		spec.OpenPresent = testPresent
	}
	return New(spec, knobs, resolver, translators)
}

func newCatalogCache(entries map[string]apimodels.Entry) *catalogCache {
	c := catalogCacheOn(store.NewPresentForm())
	if len(entries) > 0 {
		c.seed(entries, time.Time{})
	}
	return c
}

func newCatalogOwner(inner auth.TokenResolver, route string) *catalogOwner {
	return newOwnerFor(&catalogOwner{inner: inner, original: inner, cache: newOwnerCache(store.NewPresentForm(), route, strings.HasSuffix(route, "\x00"+chatgptNativeBase)), route: route})
}
