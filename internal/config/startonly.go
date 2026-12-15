package config

import (
	"fmt"
	"reflect"
	"strings"
)

type startOnlyKey struct {
	name string
	of   func(Config) any
}

var startOnlyKeys = []startOnlyKey{
	{"peers", func(c Config) any { return c.Peers }},
	{"troupe", func(c Config) any { return c.Troupe }},
	{"federation", func(c Config) any { return c.Federation }},
	{"authz.protected_keys", func(c Config) any { return c.Authz.ProtectedKeys }},
	{"authz.issuer_stale", func(c Config) any { return c.Authz.IssuerStale }},
	{"authz.troupe_issuers", func(c Config) any { return c.Authz.TroupeIssuers }},

	{"store", func(c Config) any { return c.Store }},
	{"memory", func(c Config) any { return c.Memory }},
	{"telemetry", func(c Config) any { return c.Telemetry }},
	{"trunks", func(c Config) any { return c.Trunks }},
	{"angelus.path", func(c Config) any { return c.Angelus.Path }},
	{"endpoint", func(c Config) any { return c.Endpoint }},
	{"authz.owner", func(c Config) any { return c.Authz.Owner }},
	{"authz.owner_principals", func(c Config) any { return c.Authz.OwnerPrincipals }},
	{"authz.peercred", func(c Config) any { return c.Authz.Peercred }},
	{"authz.peer_check", func(c Config) any { return c.Authz.PeerCheck }},
	{"authz.issuers", func(c Config) any { return c.Authz.Issuers }},
	{"authz.api_keys", func(c Config) any { return c.Authz.APIKeys }},
	{"authz.upstream", func(c Config) any { return c.Authz.Upstream }},
	{"tools.cgroup", func(c Config) any { return c.Tools.Cgroup }},
}

func StartOnlyChanges(running, fresh *Loaded) []string {
	var changed []string
	for _, k := range startOnlyKeys {
		if !reflect.DeepEqual(k.of(running.Config), k.of(fresh.Config)) {
			changed = append(changed, k.name)
		}
	}
	return changed
}

type StartOnlyError struct{ Keys []string }

func (e *StartOnlyError) Error() string {
	return fmt.Sprintf("the config changes %s, which the daemon reads only at start; restart it (figaro stop, then any command) to apply", strings.Join(e.Keys, ", "))
}

func (l *Loaded) WithDefaultOutfit(name string) *Loaded {
	if l == nil {
		l = &Loaded{}
	}
	next := *l
	if name != "" {
		next.Config.DefaultOutfit = name
	}
	return &next
}
