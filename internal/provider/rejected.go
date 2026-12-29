package provider

import (
	"net/http"
	"strings"
)

type Rejected struct {
	Status int
	Err    error
}

func (e *Rejected) Error() string { return e.Err.Error() }

func (e *Rejected) Unwrap() error { return e.Err }

func (e *Rejected) HTTPStatus() int { return e.Status }

func RejectedStatus(status int, err error) error {
	if err == nil {
		return nil
	}
	if status == http.StatusServiceUnavailable && strings.Contains(err.Error(), "sign-in needed") {
		status = http.StatusUnauthorized
	}
	return &Rejected{Status: status, Err: err}
}
