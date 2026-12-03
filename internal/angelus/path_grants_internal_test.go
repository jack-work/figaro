package angelus

import (
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/sandbox"
	sandboxpkg "github.com/jack-work/figaro/internal/sandbox"
	"github.com/jack-work/figaro/internal/store"
)

func grantsJSON(t *testing.T, gs ...form.PathGrant) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(gs)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func setForm(t *testing.T, b *store.XwalBackend, id string, set map[string]json.RawMessage) {
	t.Helper()
	if _, err := b.ApplyForm(id, form.Build(form.Snapshot{}, set, nil)); err != nil {
		t.Fatal(err)
	}
}

func newForm(t *testing.T, b *store.XwalBackend, set map[string]json.RawMessage) string {
	t.Helper()
	if len(set) == 0 {
		set = map[string]json.RawMessage{"name": quoted("plain")}
	}
	id, _, err := b.CreateForm("", form.Build(form.Snapshot{}, set, nil))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func quoted(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

func TestABoxOpensWithItsOwnGrantsAndThoseOfTheRolesItHoldsAndNoOthers(t *testing.T) {
	b, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	now := time.Now()
	host, _ := os.Hostname()
	soon := now.Add(time.Hour)
	holder := newForm(t, b, map[string]json.RawMessage{form.PathGrantsKey: grantsJSON(t,
		form.PathGrant{Path: "/srv/own", Mode: "rw", Until: soon},
		form.PathGrant{Path: "/srv/stale", Mode: "ro", Until: now.Add(-time.Minute)},
		form.PathGrant{Path: "/srv/elsewhere", Mode: "ro", Until: soon, Node: host + "-not"},
		form.PathGrant{Path: "/srv/here", Mode: "ro", Until: soon, Node: host},
	)})
	other := newForm(t, b, nil)
	newForm(t, b, map[string]json.RawMessage{"target-aria": quoted(holder), form.PathGrantsKey: grantsJSON(t, form.PathGrant{Path: "/srv/seat", Mode: "ro", Until: soon})})
	newForm(t, b, map[string]json.RawMessage{"target-aria": quoted(other), form.PathGrantsKey: grantsJSON(t, form.PathGrant{Path: "/srv/theirs", Mode: "rw", Until: soon})})

	a := &Angelus{Backend: b}
	got, err := a.pathGrants(holder, now)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, g := range got {
		paths = append(paths, g.Path)
	}
	slices.Sort(paths)
	if want := []string{"/srv/here", "/srv/own", "/srv/seat"}; !slices.Equal(paths, want) {
		t.Fatalf("paths %v, want %v", paths, want)
	}
	for _, g := range got {
		if g.Path == "/srv/own" && !g.Write {
			t.Fatal("an rw grant arrived read-only")
		}
	}
}

type countedRenewer struct {
	mu sync.Mutex
	n  int
}

func (c *countedRenewer) Renew() error {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return nil
}

func (c *countedRenewer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

type renewingBox struct {
	sandbox.Sandbox
	*countedRenewer
}

func TestAGrantChangeEndsTheBoxSessionsOfExactlyTheFigarosItReaches(t *testing.T) {
	b, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	a := &Angelus{Backend: b}
	b.Feed(store.TopologyFeed{Grants: a.boxes.renew})
	soon := time.Now().Add(time.Hour)

	holder := newForm(t, b, nil)
	next := newForm(t, b, nil)
	bystander := newForm(t, b, nil)
	boxes := map[string]*countedRenewer{}
	for _, id := range []string{holder, next, bystander} {
		c := &countedRenewer{}
		boxes[id] = c
		a.boxes.opened(id, renewingBox{countedRenewer: c})
	}
	counts := func() [3]int { return [3]int{boxes[holder].count(), boxes[next].count(), boxes[bystander].count()} }

	role := newForm(t, b, map[string]json.RawMessage{"target-aria": quoted(holder)})
	plain := newForm(t, b, map[string]json.RawMessage{"target-aria": quoted(holder)})
	if c := counts(); c != [3]int{} {
		t.Fatalf("casting roles that grant nothing renewed boxes: %v", c)
	}

	setForm(t, b, role, map[string]json.RawMessage{form.PathGrantsKey: grantsJSON(t, form.PathGrant{Path: "/srv/seat", Mode: "ro", Until: soon})})
	if c := counts(); c != [3]int{1, 0, 0} {
		t.Fatalf("a grant on the role: renewals %v, want the holder alone", c)
	}

	setForm(t, b, role, map[string]json.RawMessage{"target-aria": quoted(next)})
	if c := counts(); c != [3]int{2, 1, 0} {
		t.Fatalf("recasting a granted role: renewals %v, want the old and the new holder", c)
	}

	setForm(t, b, plain, map[string]json.RawMessage{"target-aria": quoted(bystander)})
	if c := counts(); c != [3]int{2, 1, 0} {
		t.Fatalf("recasting a role that grants nothing renewed boxes: %v", c)
	}

	setForm(t, b, bystander, map[string]json.RawMessage{form.PathGrantsKey: grantsJSON(t, form.PathGrant{Path: "/srv/mine", Mode: "ro", Until: soon})})
	if c := counts(); c != [3]int{2, 1, 1} {
		t.Fatalf("a personal grant: renewals %v, want its figaro alone", c)
	}
}

func TestASuccessorIsBornWithoutItsPredecessorsPathGrants(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	pred, err := b.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	setForm(t, b, pred, map[string]json.RawMessage{form.PathGrantsKey: grantsJSON(t, form.PathGrant{Path: "/srv/own", Mode: "rw", Until: time.Now().Add(time.Hour)})})
	seat := newForm(t, b, map[string]json.RawMessage{"name": quoted("seat"), "target-aria": quoted(pred)})
	out, err := callForkAsFigaro(t, hs, pred, rpc.ForkRequest{FigaroID: pred, Seat: seat, Abdicates: true, RetireTTL: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := b.FormState(out.Alternative)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := snap.Get(form.PathGrantsKey); has {
		t.Fatal("a successor carries its predecessor's path grants")
	}
}

func TestAReapedRoleGrantsNothing(t *testing.T) {
	b, err := store.NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	holder := newForm(t, b, nil)
	role := newForm(t, b, map[string]json.RawMessage{"target-aria": quoted(holder), form.PathGrantsKey: grantsJSON(t, form.PathGrant{Path: "/srv/seat", Mode: "ro", Until: time.Now().Add(time.Hour)})})
	if err := b.UpdateMeta(role, func(m *store.AriaMeta) { m.ReapedAtMS = time.Now().UnixMilli() }); err != nil {
		t.Fatal(err)
	}
	got, err := (&Angelus{Backend: b}).pathGrants(holder, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("a reaped role still grants %+v", got)
	}
}

type liveWorkspace struct {
	sandbox.Sandbox
	ws string
}

func (l liveWorkspace) Workspace() string { return l.ws }

func TestTheToolsCwdFollowsTheWorkspaceOfTheRenewedSession(t *testing.T) {
	opened := sandboxpkg.Opened{Sandbox: liveWorkspace{ws: "/home/alice/dev/work"}, Workspace: "/tmp"}
	if got := cwdFromForm(nil, opened)(); got != "/home/alice/dev/work" {
		t.Fatalf("cwd %q: the workspace of the first session outlived a renew", got)
	}
}
