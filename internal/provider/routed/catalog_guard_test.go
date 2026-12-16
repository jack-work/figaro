package routed

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/catalog"
)

type catalogStep struct {
	op       string
	gen      uint64
	attempt  uint64
	ticket   uint64
	token    string
	ids      []string
	etag     string
	upstream []string
	status   int
}

type catalogExpect struct {
	ok           *bool
	generation   *uint64
	accepted     *uint64
	has          []string
	lacks        []string
	credential   string
	noCredential bool
	unstable     *bool
	rejected     *bool
	sourceError  string
	noAttempted  bool
	cleanSources bool
	etag         string
	ownerCurrent *bool
	entryName    map[string]string
}

func yes() *bool             { v := true; return &v }
func no() *bool              { v := false; return &v }
func count(n uint64) *uint64 { return &n }

func TestEveryCatalogGuardRefusesTheWriteItDefends(t *testing.T) {
	cases := []struct {
		name    string
		generic bool
		setup   []catalogStep
		op      catalogStep
		between []catalogStep
		want    catalogExpect
	}{
		{name: "a publish of the old generation lands after a rotation: refused",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "publish", gen: 0, attempt: 3, ids: []string{"b"}},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{ok: no(), generation: count(1), lacks: []string{"a", "b"}}},
		{name: "the first publish after a sign-in lands after a 401 rotation: refused",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}},
			op:      catalogStep{op: "publish", gen: 0, attempt: 1, ids: []string{"a"}},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{ok: no(), generation: count(1), lacks: []string{"a"}}},
		{name: "an older attempt's publish lands after a newer one: refused",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "publish", attempt: 2, ids: []string{"b"}},
			between: []catalogStep{{op: "publish", attempt: 3, ids: []string{"c"}}},
			want:    catalogExpect{ok: no(), has: []string{"c"}, lacks: []string{"b"}}},
		{name: "a publish decided before the catalog turned unstable does not store",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "publish", attempt: 2, ids: []string{"b"}},
			between: []catalogStep{{op: "unstable"}},
			want:    catalogExpect{ok: yes(), has: []string{"a"}, lacks: []string{"b"}}},
		{name: "a 304 for an etag another publish replaced does not revalidate",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}, etag: "e1"}},
			op:      catalogStep{op: "revalidate", attempt: 3, etag: "e1"},
			between: []catalogStep{{op: "store", ids: []string{"b"}, etag: "e2"}},
			want:    catalogExpect{ok: no(), has: []string{"b"}}},
		{name: "a 304 of an older attempt after a newer failure does not revalidate",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}, etag: "e1"}},
			op:      catalogStep{op: "revalidate", attempt: 2, etag: "e1"},
			between: []catalogStep{{op: "failure", attempt: 3}},
			want:    catalogExpect{ok: no(), sourceError: "upstream_unavailable"}},
		{name: "a failure of the old generation does not mark the rotated catalog",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "failure", gen: 0, attempt: 2},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{generation: count(1), sourceError: "authentication_required"}},
		{name: "a failure of an older attempt does not mark a newer publish",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "failure", attempt: 2},
			between: []catalogStep{{op: "publish", attempt: 3, ids: []string{"b"}}},
			want:    catalogExpect{has: []string{"b"}, cleanSources: true}},
		{name: "an attempt of the old generation does not stamp the rotated catalog",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "attempt", gen: 0, attempt: 2},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{noAttempted: true}},
		{name: "typed-503 evidence decided against two sources lands after the catalog narrowed to one: withdraws all",
			generic: true,
			setup:   []catalogStep{{op: "store", ids: []string{"x/a", "y/b"}, upstream: []string{"x", "y"}}},
			op:      catalogStep{op: "evidence", attempt: 1, upstream: []string{"x"}},
			between: []catalogStep{{op: "store", ids: []string{"x/a", "y/b"}, upstream: []string{"x"}}},
			want:    catalogExpect{lacks: []string{"x/a", "y/b"}}},
		{name: "typed-503 evidence of an older attempt after a newer publish withdraws nothing",
			generic: true,
			setup:   []catalogStep{{op: "store", ids: []string{"x/a", "y/b"}, upstream: []string{"x", "y"}}},
			op:      catalogStep{op: "evidence", attempt: 1, upstream: []string{"x"}},
			between: []catalogStep{{op: "publish", attempt: 2, ids: []string{"x/a", "y/b"}, upstream: []string{"x", "y"}}},
			want:    catalogExpect{has: []string{"x/a", "y/b"}}},
		{name: "a 403 and a 401 of one generation rotate once, the first to land",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "rotate", gen: 0, status: 403},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{generation: count(1), sourceError: "authentication_required"}},
		{name: "a 403 decided before the catalog turned unstable is not rejected",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "rotate", gen: 0, status: 403},
			between: []catalogStep{{op: "unstable"}},
			want:    catalogExpect{rejected: no(), unstable: yes()}},
		{name: "an older resolve lands after a newer one of the same account: dropped",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}},
			op:      catalogStep{op: "accept", ticket: 2, token: "B"},
			between: []catalogStep{{op: "accept", ticket: 3, token: "A"}},
			want:    catalogExpect{credential: "A", generation: count(0), accepted: count(3)}},
		{name: "an older resolve lands inside a newer one's write with no credential held: the newer one rotates",
			op:      catalogStep{op: "accept", ticket: 2, token: "B"},
			between: []catalogStep{{op: "accept", ticket: 1, token: "A"}},
			want:    catalogExpect{credential: "B", generation: count(1), accepted: count(2)}},
		{name: "an older resolve's recovery from instability lands inside a newer rotating resolve: the rotation is rejected",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "unstableLongAgo"}},
			op:      catalogStep{op: "accept", ticket: 3, token: "B"},
			between: []catalogStep{{op: "accept", ticket: 2, token: "A"}},
			want:    catalogExpect{credential: "B", generation: count(1), rejected: yes(), unstable: no()}},
		{name: "a listing fetched inside a 403 rotation's window never survives into the next generation",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "rotate", gen: 0, status: 403}, {op: "check", token: "A"}},
			op:      catalogStep{op: "rotate", gen: 1, status: 403},
			between: []catalogStep{{op: "publish", gen: 1, attempt: 5, ids: []string{"fetched-at-1"}}},
			want:    catalogExpect{generation: count(2), lacks: []string{"fetched-at-1"}}},
		{name: "a newer failure after an older revalidation still marks the source",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}, etag: "e1", upstream: []string{"fixture"}}, {op: "failure", attempt: 2}},
			op:      catalogStep{op: "failure", attempt: 5},
			between: []catalogStep{{op: "revalidate", attempt: 4, etag: "e1"}},
			want:    catalogExpect{sourceError: "upstream_unavailable"}},
		{name: "a newer publish after an older one keeps its own validator",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}, etag: "e3"}},
			op:      catalogStep{op: "publish", attempt: 3, ids: []string{"c"}, etag: "e3"},
			between: []catalogStep{{op: "publish", attempt: 2, ids: []string{"b"}, etag: "e2"}},
			want:    catalogExpect{ok: yes(), has: []string{"c"}, etag: "e3"}},
		{name: "a resolve decided before a 401 rotation marks its owner at the new generation",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "check", token: "B"}},
			op:      catalogStep{op: "accept", ticket: 2, token: "A"},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{generation: count(1), ownerCurrent: yes()}},
		{name: "an invalidate decided before a first sign-in does not sign the new credential out",
			setup:   []catalogStep{{op: "tickets", ticket: 1}},
			op:      catalogStep{op: "invalidate", token: "A"},
			between: []catalogStep{{op: "accept", ticket: 1, token: "B"}},
			want:    catalogExpect{credential: "B", generation: count(0)}},
		{name: "an invalidate decided before a 401 rotation still rotates once more",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "tickets", ticket: 1}},
			op:      catalogStep{op: "invalidate", token: "A"},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{generation: count(2), noCredential: true}},
		{name: "an invalidate never moves accepted below a newer resolve",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "tickets", ticket: 1}},
			op:      catalogStep{op: "invalidate", token: "A"},
			between: []catalogStep{{op: "accept", token: "A"}},
			want:    catalogExpect{accepted: count(4), noCredential: true}},
		{name: "a remember of an id another remember just took keeps the first",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "remember", ids: []string{"x"}, etag: "second"},
			between: []catalogStep{{op: "remember", ids: []string{"x"}, etag: "first"}},
			want:    catalogExpect{entryName: map[string]string{"x": "first"}}},
		{name: "a remember decided before a rotation leaves nothing behind",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "remember", ids: []string{"x"}},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{lacks: []string{"x", "a"}}},
		{name: "a remember decided before its owner lost the credential leaves nothing behind",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "remember", ids: []string{"x"}},
			between: []catalogStep{{op: "check", token: "B"}},
			want:    catalogExpect{lacks: []string{"x"}}},
		{name: "a remember decided before the catalog turned unstable leaves nothing behind",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}},
			op:      catalogStep{op: "remember", ids: []string{"x"}},
			between: []catalogStep{{op: "unstable"}},
			want:    catalogExpect{has: []string{"a"}, lacks: []string{"x"}}},
		{name: "a seed from persisted rows never replaces a listing that landed first",
			generic: true,
			op:      catalogStep{op: "seed", ids: []string{"old"}},
			between: []catalogStep{{op: "store", ids: []string{"new"}}},
			want:    catalogExpect{has: []string{"new"}, lacks: []string{"old"}}},
		{name: "clearing rejected for an unstable catalog does not clear it once stable again",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "publish", attempt: 1, ids: []string{"a"}}, {op: "unstable"}, {op: "rotate", gen: 0, status: 401}},
			op:      catalogStep{op: "unrejectUnstable"},
			between: []catalogStep{{op: "stable"}},
			want:    catalogExpect{rejected: yes()}},
		{name: "an owner check decided before a rotation marks the owner at the new generation",
			setup:   []catalogStep{{op: "accept", ticket: 1, token: "A"}, {op: "check", token: "B"}},
			op:      catalogStep{op: "check", token: "A"},
			between: []catalogStep{{op: "rotate", gen: 0, status: 401}},
			want:    catalogExpect{generation: count(1), ownerCurrent: yes()}},
		{name: "an owner check decided before a first sign-in marks the owner current",
			op:      catalogStep{op: "check", token: "A"},
			between: []catalogStep{{op: "accept", ticket: 1, token: "A"}},
			want:    catalogExpect{ownerCurrent: yes()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			route := "fixture\x00" + chatgptNativeBase
			if tc.generic {
				route = "fixture\x00http://generic.invalid"
			}
			o := newCatalogOwner(staticToken("unused"), route)
			p := &Provider{cat: o.cache, owner: o, now: func() time.Time { return time.Unix(2000, 0) }, spec: Spec{Name: "fixture", accountScoped: !tc.generic}}
			var ok bool
			run := func(s catalogStep) bool {
				return runCatalogStep(t, p, s)
			}
			for _, s := range tc.setup {
				run(s)
			}
			pending := tc.between
			p.cat.beforeWrite = func() {
				steps := pending
				pending = nil
				for _, s := range steps {
					run(s)
				}
			}
			ok = run(tc.op)
			p.cat.beforeWrite = nil
			if pending != nil {
				t.Fatal("the operation never reached its write: the interleaving was not exercised")
			}
			checkCatalog(t, p, tc.want, ok)
		})
	}
}

func runCatalogStep(t *testing.T, p *Provider, s catalogStep) bool {
	t.Helper()
	c := p.cat
	at := time.Unix(1000+int64(s.attempt), 0)
	switch s.op {
	case "accept":
		if s.ticket == 0 {
			s.ticket = c.tickets.Add(1)
		}
		notify, sources, generation := c.acceptResolve(p.owner.id, s.ticket, s.token, nil)
		if notify != nil {
			notify(generation, sources)
		}
	case "tickets":
		c.tickets.Store(s.ticket)
	case "check":
		_, err := p.owner.credentialGeneration(s.token)
		return err == nil
	case "publish", "store":
		entries := map[string]models.Entry{}
		var listed []catalog.Model
		for _, id := range s.ids {
			entries[id] = models.Entry{}
			listed = append(listed, catalog.Model{ID: id})
		}
		var sources []models.CatalogSource
		for _, up := range s.upstream {
			sources = append(sources, models.CatalogSource{Upstream: up, Complete: true, FetchedAt: &at})
		}
		if s.op == "store" {
			return c.storeEnvelope(entries, listed, sources, s.etag, at)
		}
		return c.storeEnvelope(entries, listed, sources, s.etag, at, s.gen, s.attempt)
	case "revalidate":
		_, ok := c.revalidated(s.etag, at, s.attempt)
		return ok
	case "failure":
		p.nativeFailure(&catalogScopeError{Code: "upstream_unavailable"}, s.gen, s.attempt)
	case "attempt":
		p.nativeAttempt(s.gen, s.attempt)
	case "evidence":
		var sources []models.CatalogSource
		for _, up := range s.upstream {
			sources = append(sources, models.CatalogSource{Upstream: up})
		}
		p.failedSourceEvidence(sources, s.gen, s.attempt)
	case "rotate":
		_ = p.catalogOwnerError(s.status, s.gen)
	case "invalidate":
		_ = p.owner.Invalidate(s.token)
	case "remember":
		p.remember(s.ids[0], models.Entry{Name: s.etag})
	case "seed":
		entries := map[string]models.Entry{}
		for _, id := range s.ids {
			entries[id] = models.Entry{}
		}
		c.seed(entries, at)
	case "unstableLongAgo":
		v := c.current()
		if err := c.apply(v, newCatalogWrite().put(keyUnstable, true).put(keyChangedAt, nanos(catalogClock().Add(-2*catalogChurn)))); err != nil {
			t.Fatal(err)
		}
	case "unstable", "stable":
		v := c.current()
		if err := c.apply(v, newCatalogWrite().put(keyUnstable, s.op == "unstable").put(keyChangedAt, nanos(catalogClock()))); err != nil {
			t.Fatal(err)
		}
	case "unrejectUnstable":
		return c.publishUnstable()
	default:
		t.Fatalf("unknown step %q", s.op)
	}
	return true
}

func checkCatalog(t *testing.T, p *Provider, want catalogExpect, ok bool) {
	t.Helper()
	v := p.cat.current()
	if want.ok != nil && ok != *want.ok {
		t.Fatalf("operation answered %v, want %v", ok, *want.ok)
	}
	if want.generation != nil && v.generation != *want.generation {
		t.Fatalf("generation %d, want %d", v.generation, *want.generation)
	}
	if want.accepted != nil && v.accepted != *want.accepted {
		t.Fatalf("accepted %d, want %d", v.accepted, *want.accepted)
	}
	for _, id := range want.has {
		if _, found := v.entries[id]; !found {
			t.Fatalf("%s missing from %v", id, v.entries)
		}
	}
	for _, id := range want.lacks {
		if _, found := v.entries[id]; found {
			t.Fatalf("%s listed, want it gone", id)
		}
	}
	for id, name := range want.entryName {
		if v.entries[id].Name != name {
			t.Fatalf("%s named %q, want %q", id, v.entries[id].Name, name)
		}
	}
	if want.credential != "" && (!v.hasCredential || v.credential != p.cat.digest(want.credential)) {
		t.Fatalf("credential is not the digest of %s", want.credential)
	}
	if want.noCredential && v.hasCredential {
		t.Fatal("credential held, want none")
	}
	if want.unstable != nil && v.unstable != *want.unstable {
		t.Fatalf("unstable %v, want %v", v.unstable, *want.unstable)
	}
	if want.rejected != nil && v.rejected != *want.rejected {
		t.Fatalf("rejected %v, want %v", v.rejected, *want.rejected)
	}
	if want.sourceError != "" {
		var got []string
		for _, s := range v.sources {
			if s.ErrorCode == nil {
				got = append(got, "-")
			} else {
				got = append(got, *s.ErrorCode)
			}
		}
		if len(got) == 0 || strings.Join(got, ",") != want.sourceError {
			t.Fatalf("source errors %v, want %s", got, want.sourceError)
		}
	}
	if want.etag != "" && v.etag != want.etag {
		t.Fatalf("validator %q, want %q", v.etag, want.etag)
	}
	if want.cleanSources {
		for _, s := range v.sources {
			if s.ErrorCode != nil {
				t.Fatalf("source carries %s from a fenced-out failure", *s.ErrorCode)
			}
		}
	}
	if want.noAttempted {
		for _, s := range v.sources {
			if s.AttemptedAt != nil {
				t.Fatalf("source stamped attempted at %v by a fenced-out attempt", s.AttemptedAt)
			}
		}
	}
	if want.ownerCurrent != nil && p.ownerCurrentIn(v) != *want.ownerCurrent {
		t.Fatalf("owner current %v, want %v", p.ownerCurrentIn(v), *want.ownerCurrent)
	}
}
