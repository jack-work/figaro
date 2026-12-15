package authz

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/jkauthz"
)

var anonymous = AnonymousPrincipal()

const webEndpoint = "/run/figaro/web.sock"

func TestAnUpstreamRequestNamingNoCallerIsAnonymousOnlyWhenConfigured(t *testing.T) {
	is := newTestIssuer(t)
	token := is.mint("u-1", "figaro-cli", 3600e9, map[string]any{"sub": "u-1", "preferred_username": "gluck"})
	scope, err := IssuerScope(is.url)
	if err != nil {
		t.Fatal(err)
	}
	user := func(name string) jkauthz.Principal {
		return jkauthz.Principal{Kind: jkauthz.KindUser, ID: name + "@" + scope}
	}
	for _, row := range []struct {
		name      string
		anonymous bool
		reverify  bool
		headers   map[string]string
		want      jkauthz.Principal
	}{
		{name: "no headers, flag off", headers: map[string]string{}},
		{name: "no headers, flag on", anonymous: true, headers: map[string]string{}, want: anonymous},
		{name: "no headers, flag on, reverify on", anonymous: true, reverify: true, headers: map[string]string{}, want: anonymous},
		{name: "a user, flag on", anonymous: true, headers: map[string]string{"Remote-User": "gluck"}, want: user("gluck")},
		{name: "a user named anonymous is a user", anonymous: true, headers: map[string]string{"Remote-User": "anonymous"}, want: user("anonymous")},
		{name: "a user named anonymous:public is a user", anonymous: true, headers: map[string]string{"Remote-User": "anonymous:public"}, want: user("anonymous:public")},
		{name: "an empty Remote-User is not absent", anonymous: true, headers: map[string]string{"Remote-User": ""}},
		{name: "groups with no user", anonymous: true, headers: map[string]string{"Remote-Groups": "figaro-admin"}},
		{name: "a principal kind with no user", anonymous: true, headers: map[string]string{"Remote-Principal": "human"}},
		{name: "a client with no user", anonymous: true, headers: map[string]string{"Remote-Client": "sandbox-dev-3"}},
		{name: "a bearer with no user, reverify off", anonymous: true, headers: map[string]string{"Authorization": "Bearer " + token}},
		{name: "a bearer with no user, reverify on", anonymous: true, reverify: true, headers: map[string]string{"Authorization": "Bearer " + token}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var reverify *Issuers
			if row.reverify {
				reverify = is.bearer(t)
			}
			u, err := NewUpstream(config.UpstreamConfig{Issuer: is.url, Reverify: row.reverify, Anonymous: row.anonymous}, webEndpoint, "", reverify)
			if err != nil {
				t.Fatal(err)
			}
			h := http.Header{}
			for k, v := range row.headers {
				h[k] = []string{v}
			}
			s, err := u.Subject(context.Background(), h)
			if row.want.IsZero() {
				if !errors.Is(err, ErrUnadmitted) {
					t.Fatalf("admitted as %+v (%v), want refused", s, err)
				}
				return
			}
			if err != nil || s.Principal != row.want || len(s.Groups) != 0 {
				t.Fatalf("got %+v %v, want %s", s, err, row.want)
			}
		})
	}
}

func TestAnAnonymousUpgradeTakesNoDelegation(t *testing.T) {
	u, err := NewUpstream(config.UpstreamConfig{Issuer: kelliher, Anonymous: true}, webEndpoint, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest(http.MethodGet, "http://fig/", nil)
	r.Header.Set(DelegateHeader, "user:gluck@auth.kelliher.info")
	if _, err := u.AdmitRequest(context.Background(), r); err == nil {
		t.Fatal("an anonymous upgrade acted for a user")
	}
	r.Header.Del(DelegateHeader)
	ctx, err := u.AdmitRequest(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	s, err := SubjectOf(ctx)
	if err != nil || s.Principal != anonymous {
		t.Fatalf("%+v %v", s, err)
	}
	if _, ok := DelegatedVia(s); ok {
		t.Fatal("anonymous acts through a delegation")
	}
	if _, ok := OnBehalfOf(ctx); ok {
		t.Fatal("anonymous acts on behalf of a user")
	}
	if _, ok := BearerOf(ctx); ok {
		t.Fatal("anonymous carries a bearer")
	}
}

func TestNoIssuerUidOwnerOrEdgeServiceMayBeAnonymous(t *testing.T) {
	for name, build := range map[string]func() error{
		"a uid": func() error {
			_, err := NewPeercred(1000, config.PeercredConfig{UIDs: map[string]string{"1001": "anonymous:public"}})
			return err
		},
		"the daemon's own uid": func() error {
			_, err := NewPeercred(1000, config.PeercredConfig{UIDs: map[string]string{"1000": "anonymous:public"}})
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
		"the owner": func() error {
			_, err := OwnerOf(config.AuthzConfig{Owner: "anonymous:public"}, me)
			return err
		},
		"an owner principal": func() error {
			_, err := OwnerPrincipalsOf(config.AuthzConfig{OwnerPrincipals: []string{"anonymous:public"}}, me)
			return err
		},
		"a delegated user": func() error {
			_, err := PrepareDelegations([]config.DelegationConfig{{Principal: "service:svc@auth.kelliher.info", Users: []string{"anonymous:public"}}})
			return err
		},
		"a delegating service": func() error {
			_, err := PrepareDelegations([]config.DelegationConfig{{Principal: "anonymous:public", Users: []string{"user:a@auth.kelliher.info"}}})
			return err
		},
	} {
		if build() == nil {
			t.Errorf("%s may be anonymous", name)
		}
	}
}

const treeForm = "@4e0a1d5c8b7f2e3a9c6d0b1f2a3e4d5c"

func anonymousPolicy(grants, principal string) string {
	return `
[roles.tree-public]
permissions = [` + grants + `]

[[bind]]
role = "tree-public"
principals = ["` + principal + `"]
`
}

func TestAPolicyMayGrantAnonymousOnlyReadsOfNamedForms(t *testing.T) {
	for _, row := range []struct {
		grants, principal string
		refused           string
	}{
		{grants: `"read:aria:` + treeForm + `", "listen:aria:` + treeForm + `"`, principal: "anonymous:public"},
		{grants: `"read:aria:aaaa0001", "list:aria:aaaa0001"`, principal: "anonymous:*"},
		{grants: `"read:role:` + treeForm + `"`, principal: "anonymous:public", refused: "read:role:" + treeForm},
		{grants: `"listen:role:` + treeForm + `"`, principal: "anonymous:*", refused: "listen:role:" + treeForm},
		{grants: `"send:aria:` + treeForm + `"`, principal: "anonymous:public", refused: "send:aria:" + treeForm},
		{grants: `"set:aria:` + treeForm + `"`, principal: "anonymous:public", refused: "set:aria:" + treeForm},
		{grants: `"delete:aria:` + treeForm + `"`, principal: "anonymous:*", refused: "delete:aria:" + treeForm},
		{grants: `"*:aria:` + treeForm + `"`, principal: "anonymous:public", refused: "*:aria:" + treeForm},
		{grants: `"read:*"`, principal: "anonymous:public", refused: "read:*"},
		{grants: `"read:unboxed"`, principal: "anonymous:public", refused: "read:unboxed"},
		{grants: `"read:owner:self"`, principal: "anonymous:public", refused: "read:owner:self"},
		{grants: `"read:lineage:aaaa0001"`, principal: "anonymous:public", refused: "read:lineage:aaaa0001"},
		{grants: `"read:sandboxed:self"`, principal: "anonymous:public", refused: "read:sandboxed:self"},
		{grants: `"read:troupe:estate"`, principal: "anonymous:public", refused: "read:troupe:estate"},
		{grants: `"read:aria:` + treeForm + `#people.name"`, principal: "anonymous:public", refused: "read:aria:" + treeForm + "#people.name"},
		{grants: `"read:aria:` + treeForm + `"`, principal: "anonymous:someone", refused: "anonymous:someone"},
		{grants: `"read:aria:` + treeForm + `"`, principal: "spain/anonymous:public", refused: "spain/anonymous:public"},
	} {
		path := filepath.Join(t.TempDir(), "policy.toml")
		if err := os.WriteFile(path, []byte(anonymousPolicy(row.grants, row.principal)), 0o600); err != nil {
			t.Fatal(err)
		}
		err := NewPolicies(me, facts()).Reload(path)
		switch {
		case row.refused == "" && err != nil:
			t.Errorf("%s to %s: refused: %v", row.grants, row.principal, err)
		case row.refused != "" && (err == nil || !strings.Contains(err.Error(), row.refused)):
			t.Errorf("%s to %s: %v, want a refusal naming %s", row.grants, row.principal, err, row.refused)
		}
	}
}

func TestATroupePolicyMayNotBindAnonymous(t *testing.T) {
	p := NewPolicies(me, facts())
	for _, principal := range []string{"anonymous:public", "anonymous:*"} {
		if err := p.SetTroupe("estate", []byte(anonymousPolicy(`"read:aria:`+treeForm+`"`, principal))); err == nil {
			t.Errorf("a troupe policy bound %s", principal)
		}
	}
}

func TestAnonymousHoldsOnlyItsGrantAndItsRefusalsNameOnlyTheRequest(t *testing.T) {
	p := loaded(t, `
[roles.owner]
permissions = ["*:*"]

[roles.everyone]
permissions = ["read:aria:bbbb0001"]

[roles.tree-public]
permissions = ["read:aria:`+treeForm+`", "listen:aria:`+treeForm+`"]

[[bind]]
role = "owner"
principals = ["user:1000"]

[[bind]]
role = "everyone"
principals = ["user:*", "sandbox:*", "service:*"]

[[bind]]
role = "tree-public"
principals = ["anonymous:public"]
`)
	s := subject(anonymous)
	for _, row := range []struct {
		verb  rpc.Verb
		r     Resource
		allow bool
	}{
		{rpc.VerbRead, Aria(treeForm), true},
		{rpc.VerbListen, Aria(treeForm), true},
		{rpc.VerbSend, Aria(treeForm), false},
		{rpc.VerbSet, Aria(treeForm), false},
		{rpc.VerbDelete, Aria(treeForm), false},
		{rpc.VerbFork, Aria(treeForm), false},
		{rpc.VerbKill, Aria(treeForm), false},
		{rpc.VerbCast, Aria(treeForm), false},
		{rpc.VerbCreate, Daemon, false},
		{rpc.VerbMint, Daemon, false},
		{rpc.VerbAdmin, Daemon, false},
		{rpc.VerbRead, Aria("bbbb0001"), false},
		{rpc.VerbRead, Aria("aaaa0002"), false},
		{rpc.VerbUse, Sandbox("local"), false},
	} {
		v := p.Allow(s, row.verb, row.r)
		if v.Allowed != row.allow {
			t.Errorf("%s on %s: allowed %v, want %v (%s)", row.verb, row.r, v.Allowed, row.allow, v.Reason())
			continue
		}
		if row.allow {
			continue
		}
		want := "anonymous:public may not " + string(row.verb) + " on " + row.r.String()
		if v.Reason() != want {
			t.Errorf("%s on %s: refusal %q, want %q", row.verb, row.r, v.Reason(), want)
		}
	}
	if !p.HoldsRole(s) {
		t.Error("anonymous holds no role")
	}
	if IsOwner(me, s) {
		t.Error("anonymous is the owner")
	}
}

func TestUnboundAnonymousHoldsNoRole(t *testing.T) {
	p := loaded(t, `
[roles.owner]
permissions = ["*:*"]

[[bind]]
role = "owner"
principals = ["user:1000"]
`)
	if p.HoldsRole(subject(anonymous)) {
		t.Fatal("anonymous seated by a policy that does not bind it")
	}
}
