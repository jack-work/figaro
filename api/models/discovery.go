package models

import (
	"time"
)

type CatalogSource struct {
	Upstream    string     `json:"upstream"`
	Source      string     `json:"source"`
	Scope       string     `json:"scope"`
	FetchedAt   *time.Time `json:"fetched_at"`
	ValidatedAt *time.Time `json:"validated_at"`
	AttemptedAt *time.Time `json:"attempted_at"`
	Stale       bool       `json:"stale"`
	Complete    bool       `json:"complete"`
	ErrorCode   *string    `json:"error_code"`
	Persistence string     `json:"persistence"`
}

type Discovery struct {
	State     string     `json:"state"`
	Source    string     `json:"source"`
	Scope     string     `json:"scope"`
	FetchedAt *time.Time `json:"fetched_at"`
	Stale     bool       `json:"stale"`
}

type Entitlement struct {
	State string `json:"state"`
}

type AdapterEvidence struct {
	Source  string `json:"source"`
	Version string `json:"version"`
}

type Adapter struct {
	State    string            `json:"state"`
	Reasons  []string          `json:"reasons"`
	Protocol string            `json:"protocol"`
	Evidence []AdapterEvidence `json:"evidence"`
}

func (s CatalogSource) Quarantined() bool {
	return s.ErrorCode != nil && (*s.ErrorCode == "authentication_required" || *s.ErrorCode == "permission_denied")
}
