package angelus

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func TestTheLiveBoundCoversEveryOwnerAndLineageHeldSystemKey(t *testing.T) {
	var want []string
	rows := form.Registry()
	for _, r := range rows {
		if !strings.HasPrefix(r.Path, "system.") || (r.Writer != form.WriterOwner && r.Writer != form.WriterLineage) {
			continue
		}
		path := strings.ReplaceAll(r.Path, "<name>", "probe")
		if slices.ContainsFunc(rows, func(o form.Spec) bool { return strings.HasPrefix(o.Path, r.Path+".") }) {
			path += ".probe"
		}
		want = append(want, path)
	}
	require.NotEmpty(t, want)
	snap := form.Snapshot{}
	for _, p := range want {
		snap = snap.SetPath(p, json.RawMessage(`"v"`))
	}
	got := authorityLeaves(snap)
	for _, p := range want {
		require.Contains(t, got, p, "the live bound walks %s", p)
	}
}

func TestTheLiveBoundReadsTheParentWhenItIsApplied(t *testing.T) {
	backend := store.NewTestBackend(t)
	parent, _, err := backend.ForkWith("", 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"p"`)}, nil))
	require.NoError(t, err)
	set := func(raw string) {
		_, err := backend.ApplyFormPrivileged(parent, form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.grants.outfits": json.RawMessage(raw)}, nil))
		require.NoError(t, err)
	}
	h := &handlers{angelus: &Angelus{Backend: backend}}
	set(`["mock","lasting"]`)
	bound := h.boundByTheLiveBoard(parent, form.Patch{})
	set(`["mock"]`)

	born := form.Snapshot{}.SetPath("system.grants.outfits", json.RawMessage(`["mock","lasting"]`))
	p, err := bound(born)
	require.NoError(t, err)
	got, _ := born.Apply(p).Get("system.grants.outfits")
	require.JSONEq(t, `["mock"]`, string(got), "a narrowing made after the bound was built and before it is applied binds the fork")
}

func TestAChildPolicyLeafTheBirthChoseIsKeptAndTheRestFollowsTheParent(t *testing.T) {
	born := form.Snapshot{}.SetPath(form.ChildPolicyKey, json.RawMessage(`{"system.scopes":["read:*"],"mantra":"cut"}`))
	live := form.Snapshot{}.SetPath(form.ChildPolicyKey, json.RawMessage(`{"system.scopes":["send:*"],"mantra":"now"}`))
	birth := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.ChildPolicyKey: json.RawMessage(`{"mantra":"cut"}`)}, nil)
	raw, changed, err := policyNoWiderThanNow(born, live, birth)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"system.scopes":["send:*"],"mantra":"cut"}`, string(raw))
}
