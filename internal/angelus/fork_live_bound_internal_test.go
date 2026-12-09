package angelus

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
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
