package auth

import (
	"fmt"
	"io"
	"net/http"
)

type RenewalError struct{ Err error }

func (e *RenewalError) Error() string {
	return fmt.Sprintf("HTTP 401, and no fresh token: %v", e.Err)
}

func (e *RenewalError) Unwrap() error { return e.Err }

func SendRenewing(r TokenResolver, send func(token string) (*http.Response, error)) (*http.Response, error) {
	token, err := r.Resolve()
	if err != nil {
		if lr, ok := SignInNeeded(err); ok {
			return nil, lr
		}
		return nil, fmt.Errorf("resolve token: %w", err)
	}
	resp, err := send(token)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || token == "" {
		return resp, err
	}
	if ierr := r.Invalidate(token); ierr != nil {
		if lr, ok := SignInNeeded(ierr); ok {
			discard(resp)
			return nil, lr
		}
		discard(resp)
		return nil, &RenewalError{Err: ierr}
	}
	fresh, err := r.Resolve()
	if err != nil {
		resp.Body.Close()
		if lr, ok := SignInNeeded(err); ok {
			return nil, lr
		}
		return nil, &RenewalError{Err: err}
	}
	if fresh == token {
		return resp, nil
	}
	discard(resp)
	return send(fresh)
}

func discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}

func Optional(r TokenResolver) TokenResolver { return optional{inner: r} }

type optional struct {
	inner TokenResolver
}

func (o optional) Resolve() (string, error) {
	tok, err := o.inner.Resolve()
	if err != nil {
		return "", nil
	}
	return tok, nil
}

func (o optional) Invalidate(token string) error { return o.inner.Invalidate(token) }
