package provider

import "testing"

// These two say that the request as written is not taken, so another shape of
// it may be. Every other status says something about the caller, the model,
// the size or the hour.
func TestWhichStatusRefusesTheRequest(t *testing.T) {
	for status, want := range map[int]bool{
		400: true, 422: true,
		200: false, 401: false, 402: false, 403: false, 404: false, 409: false,
		413: false, 429: false, 500: false, 502: false, 529: false, 0: false,
	} {
		if got := RefusesTheRequest(status); got != want {
			t.Errorf("RefusesTheRequest(%d) = %v, want %v", status, got, want)
		}
	}
}
