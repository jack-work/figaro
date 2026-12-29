package figaro

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/provider"
)

func TestAFailureIsCalledWhatItWas(t *testing.T) {
	answered := func(status int, text string) error {
		return fmt.Errorf("send: %w", provider.RejectedStatus(status, errors.New(text)))
	}
	cooling := &auth.CooldownError{Endpoint: "token.example", NextTry: time.Now()}
	for _, tc := range []struct {
		name string
		err  error
		want FailureCategory
	}{
		{"429", answered(429, "slow down"), FailureRateLimited},
		{"401", answered(401, "token expired"), FailureAuth},
		{"a gateway with no sign-in", answered(503, "upstream credential unavailable: minter sign-in needed"), FailureAuth},
		{"503", answered(503, "overloaded"), FailureProviderError},
		{"400", answered(400, "bad request"), FailureProviderError},
		{"a renewal that failed", &auth.RenewalError{Err: errors.New("no route")}, FailureAuth},
		{"a renewal behind a cooldown", &auth.RenewalError{Err: cooling}, FailureRateLimited},
	} {
		require.Equal(t, tc.want, failureCategory(tc.err), tc.name)
	}
}
