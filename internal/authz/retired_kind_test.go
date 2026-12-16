package authz

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/config"
)

const anonymousBindPolicy = `
[roles.tree-public]
permissions = ["read:aria:@4e0a1d5c8b7f2e3a9c6d0b1f2a3e4d5c"]

[[bind]]
role = "tree-public"
principals = ["PRINCIPAL"]
`

// The anonymous kind of 0.103.10 is refused wherever a principal parses, so
// a config or policy left unmigrated fails loudly at load and names what
// replaced it, instead of loading a bind that no caller can ever match.
func TestTheRemovedAnonymousKindIsRefusedWhereverAPrincipalParses(t *testing.T) {
	policy := func(principal string) []byte {
		return []byte(strings.ReplaceAll(anonymousBindPolicy, "PRINCIPAL", principal))
	}
	nodePolicy := func(principal string) error {
		path := filepath.Join(t.TempDir(), "policy.toml")
		if err := os.WriteFile(path, policy(principal), 0o600); err != nil {
			t.Fatal(err)
		}
		return NewPolicies(me, facts()).Reload(path)
	}
	rows := map[string]func() error{
		"a node policy binding anonymous:public": func() error { return nodePolicy("anonymous:public") },
		"a node policy binding anonymous:*":      func() error { return nodePolicy("anonymous:*") },
		"a node policy binding another node's":   func() error { return nodePolicy("spain/anonymous:public") },
		"a troupe policy binding anonymous:*": func() error {
			return NewPolicies(me, facts()).SetTroupe("estate", policy("anonymous:*"))
		},
		"a uid": func() error {
			_, err := NewPeercred(1000, config.PeercredConfig{UIDs: map[string]string{"1001": "anonymous:public"}})
			return err
		},
		"the daemon's own uid": func() error {
			_, err := NewPeercred(1000, config.PeercredConfig{UIDs: map[string]string{"1000": "anonymous:public"}})
			return err
		},
		"the owner": func() error {
			_, err := OwnerOf(config.AuthzConfig{Owner: "anonymous:public"}, me)
			return err
		},
		"an issuer client": func() error {
			_, err := NewIssuers([]config.IssuerConfig{{Issuer: "https://a", JWKS: "http://j", Clients: map[string]string{"x": "anonymous"}}}, nil, nil)
			return err
		},
		"an edge service": func() error {
			_, err := NewUpstream(config.UpstreamConfig{Issuer: kelliher, Services: map[string]string{"x": "anonymous"}}, webEndpoint, "", nil)
			return err
		},
	}
	for name, load := range rows {
		err := load()
		if err == nil || !strings.Contains(err.Error(), "removed in figaro 0.104") || !strings.Contains(err.Error(), "user:public@<issuer scope>") {
			t.Errorf("%s: %v, want a refusal naming the replacement", name, err)
		}
	}
}
