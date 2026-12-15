package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"time"
)

type AuthzConfig struct {
	Owner           string             `toml:"owner"`
	OwnerPrincipals []string           `toml:"owner_principals"`
	Policy          string             `toml:"policy"`
	TroupeIssuers   *bool              `toml:"troupe_issuers"`
	Peercred        PeercredConfig     `toml:"peercred"`
	Upstream        UpstreamConfig     `toml:"upstream"`
	Issuers         []IssuerConfig     `toml:"issuers"`
	Delegation      []DelegationConfig `toml:"delegation"`
	APIKeys         []APIKeyConfig     `toml:"api_keys"`
	ProtectedKeys   string             `toml:"protected_keys"`
	IssuerStale     string             `toml:"issuer_stale"`
	PeerCheck       *bool              `toml:"peer_check"`

	EnforceKeyGrants    bool `toml:"enforce_key_grants"`
	EnforceChildPolicy  bool `toml:"enforce_child_policy"`
	EnforceLineageReach bool `toml:"enforce_lineage_reach"`
	EnforceQuota        bool `toml:"enforce_quota"`

	ForkMaxChildren int `toml:"fork_max_children"`
}

type APIKeyConfig struct {
	ID        string    `toml:"id"`
	Principal string    `toml:"principal"`
	SHA256    string    `toml:"sha256"`
	NotAfter  time.Time `toml:"not_after"`
	Nodes     []string  `toml:"nodes"`
}

type DelegationConfig struct {
	Principal string   `toml:"principal"`
	Users     []string `toml:"users"`
}

type PeercredConfig struct {
	UIDs map[string]string `toml:"uids"`
}

type UpstreamConfig struct {
	Issuer    string            `toml:"issuer"`
	Services  map[string]string `toml:"services"`
	Reverify  bool              `toml:"reverify"`
	Anonymous bool              `toml:"anonymous"`
}

type IssuerConfig struct {
	Issuer   string            `toml:"issuer"`
	JWKS     string            `toml:"jwks"`
	Userinfo string            `toml:"userinfo"`
	Audience string            `toml:"audience"`
	Types    []string          `toml:"types"`
	Users    []string          `toml:"users"`
	Clients  map[string]string `toml:"clients"`
}

var errRetiredBearer = errors.New("[authz.bearer] is now [[authz.issuers]]: same keys, one table per issuer, and principals carry the issuer (user:jack@auth.kelliher.info)")

const (
	ProtectedByLineage = "lineage"
	ProtectedOpen      = "open"
)

func (c AuthzConfig) ProtectsByLineage() bool { return c.ProtectedKeys != ProtectedOpen }

func (c AuthzConfig) checkProtectedKeys() error {
	switch c.ProtectedKeys {
	case "", ProtectedByLineage, ProtectedOpen:
		return nil
	}
	return fmt.Errorf("[authz] protected_keys = %q: want %q or %q", c.ProtectedKeys, ProtectedByLineage, ProtectedOpen)
}

const DefaultIssuerStale = 24 * time.Hour

func (c AuthzConfig) IssuerStaleFor() (time.Duration, error) {
	switch c.IssuerStale {
	case "":
		return DefaultIssuerStale, nil
	case "0":
		return 0, nil
	}
	d, err := time.ParseDuration(c.IssuerStale)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("[authz] issuer_stale = %q: want a positive duration, or \"0\" to fail closed the moment an issuer is unreachable", c.IssuerStale)
	}
	return d, nil
}

func (c AuthzConfig) ChecksPeers() bool {
	if c.PeerCheck != nil {
		return *c.PeerCheck
	}
	return runtime.GOOS == "linux"
}

func (c AuthzConfig) TakesTroupeIssuers() bool {
	return c.TroupeIssuers == nil || *c.TroupeIssuers
}

func (l *Loaded) ForkMaxChildren() int {
	if l == nil {
		return 0
	}
	return l.cfg().Authz.ForkMaxChildren
}

func (c Config) validateForkMaxChildren() error {
	if c.Authz.ForkMaxChildren < 0 {
		return fmt.Errorf("authz.fork_max_children is %d; give 0 or more", c.Authz.ForkMaxChildren)
	}
	return nil
}

func (l *Loaded) PolicyPath() string {
	p := l.cfg().Authz.Policy
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	if o := l.Origin("authz.policy"); o != "" && len(l.Bases) > 0 {
		return filepath.Join(filepath.Dir(o), p)
	}
	return filepath.Join(l.dir(), p)
}
