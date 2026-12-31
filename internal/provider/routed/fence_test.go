package routed

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
	"github.com/jack-work/figaro/internal/provider"
)

func TestAnOutOfOrderResolveNeverFailsRouting(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	resolver := ownerResolver{resolve: func() (string, error) {
		switch calls.Add(1) {
		case 1:
			return "older", nil
		case 2:
			close(entered)
			<-release
			return "older", nil
		}
		return "newer", nil
	}}
	p := nativeOwnerFixture(t, resolver, func(int32) (int, string) { return 200, `{"models":[{"slug":"future"}]}` })
	_, err := p.owner.Resolve()
	require.NoError(t, err)
	held := make(chan error, 1)
	go func() { _, err := p.route(context.Background(), "future"); held <- err }()
	<-entered
	_, err = p.route(context.Background(), "future")
	require.NoError(t, err)
	close(release)
	require.NoError(t, <-held, "a Resolve that completes after a newer one must not fail the turn")
}

func TestInvalidateWithdrawsRowsEvenWhenTheTokenDoesNotChange(t *testing.T) {
	p := nativeOwnerFixture(t, staticToken("same"), func(int32) (int, string) { return 200, `{"models":[{"slug":"future"}]}` })
	_, err := p.Models(context.Background())
	require.NoError(t, err)
	_, found := p.lookup("future")
	require.True(t, found)
	require.NoError(t, p.resolver.Invalidate("same"))
	_, found = p.lookup("future")
	require.False(t, found, "an invalidated credential's rows survived")
}

func TestA304ThatOutlivesItsGenerationCannotRevalidate(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var token atomic.Value
	token.Store("synthetic-a")
	p := nativeOwnerFixture(t, ownerResolver{resolve: func() (string, error) { return token.Load().(string), nil }}, func(n int32) (int, string) {
		if n == 1 {
			return 200, `{"models":[{"slug":"old"}]}`
		}
		close(entered)
		<-release
		return 304, ""
	})
	held := catalogClient
	catalogClient = &http.Client{Transport: nativeCatalogRoundTrip(func(req *http.Request) (*http.Response, error) {
		resp, err := held.Transport.RoundTrip(req)
		if err == nil {
			resp.Header.Set("ETag", `"v1"`)
		}
		return resp, err
	})}
	t.Cleanup(func() { catalogClient = held })
	_, err := p.Models(context.Background())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	require.NoError(t, p.resolver.Invalidate("synthetic-a"))
	token.Store("synthetic-b")
	_, _ = p.owner.Resolve()
	close(release)
	require.Error(t, <-done)
	_, found := p.lookup("old")
	require.False(t, found, "a 304 for the old generation revalidated its rows into the new one")
}

func TestAnOlderAttemptThatWasOvertakenAnswersWithTheNewerList(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	held := catalogClient
	catalogClient = &http.Client{Transport: nativeCatalogRoundTrip(func(req *http.Request) (*http.Response, error) {
		body := `{"data":[{"id":"new"}]}`
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			body = `{"data":[{"id":"old"}]}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	t.Cleanup(func() { catalogClient = held })
	p, err := newTested(Spec{Name: t.Name(), BaseURL: func() string { return "http://attempt-order.invalid" }, Catalog: "/models", Mapping: catalog.Mapping{List: "data"}}, provider.Knobs{}, staticToken("synthetic"), nil)
	require.NoError(t, err)
	var late []provider.ModelInfo
	done := make(chan error, 1)
	go func() {
		var err error
		late, err = p.Models(context.Background())
		done <- err
	}()
	<-entered
	_, err = p.Models(context.Background())
	require.NoError(t, err)
	close(release)
	require.NoError(t, <-done, "whoever was overtaken while listing is not told that listing failed")
	require.Len(t, late, 1)
	require.Equal(t, "new", late[0].ID)
	_, newer := p.lookup("new")
	_, older := p.lookup("old")
	require.True(t, newer)
	require.False(t, older, "an older attempt replaced a newer success")
}

func TestASendUnderANewerCredentialIsRefusedBeforeAnyRequest(t *testing.T) {
	var calls atomic.Int32
	resolver := ownerResolver{resolve: func() (string, error) {
		if calls.Add(1) == 1 {
			return "first", nil
		}
		return fmt.Sprintf("rotated-%d", calls.Load()), nil
	}}
	var gets atomic.Int32
	p := nativeOwnerFixture(t, resolver, func(int32) (int, string) { gets.Add(1); return 200, `{"models":[{"slug":"future"}]}` })
	_, err := p.Models(context.Background())
	require.Error(t, err)
	require.Zero(t, gets.Load(), "a catalog GET went out under a credential that was not the one validated")
	_, found := p.lookup("future")
	require.False(t, found)
	var _ = models.Entry{}
}

func TestATransientResolveErrorKeepsNativeRows(t *testing.T) {
	var calls atomic.Int32
	resolver := ownerResolver{resolve: func() (string, error) {
		if calls.Add(1) == 4 {
			return "", fmt.Errorf("credential store briefly unreachable")
		}
		return "same", nil
	}}
	p := nativeOwnerFixture(t, resolver, func(int32) (int, string) { return 200, `{"models":[{"slug":"future"}]}` })
	_, err := p.Models(context.Background())
	require.NoError(t, err)
	_, err = p.owner.Resolve()
	require.Error(t, err)
	_, found := p.lookup("future")
	require.True(t, found, "a transient Resolve error that is not a sign-in refusal dropped the catalog")
	_, current := p.CatalogAuthority()
	require.True(t, current)
}

func TestAStaleTokenAtGenerationZeroIsRefusedBeforeAnyRequest(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	resolver := ownerResolver{resolve: func() (string, error) {
		switch calls.Add(1) {
		case 1:
			return "account-a", nil
		case 2:
			close(entered)
			<-release
			return "account-a", nil
		}
		return "account-b", nil
	}}
	var gets atomic.Int32
	p := nativeOwnerFixture(t, resolver, func(int32) (int, string) { gets.Add(1); return 200, `{"models":[{"slug":"future"}]}` })
	done := make(chan error, 1)
	go func() { _, err := p.Models(context.Background()); done <- err }()
	<-entered
	_, err := p.owner.Resolve()
	require.NoError(t, err)
	close(release)
	require.Error(t, <-done)
	require.Zero(t, gets.Load(), "a GET went out with a token the owner no longer accepts")
}
