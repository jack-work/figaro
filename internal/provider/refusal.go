package provider

import "net/http"

func RefusesTheRequest(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}
