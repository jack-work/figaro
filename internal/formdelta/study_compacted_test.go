package formdelta

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

// A figaro slept while its studied form moved on, and the versions in between
// were merged. It is told what differs from what it was shown, with the mark
// that the details are gone and of how many versions.
func TestASleeperIsToldTheNetOfACompactedWindow(t *testing.T) {
	be, err := store.NewXwalBackend(t.TempDir(), 64<<10)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	be.SetStudyFolder(func(id string, log arialog.Log[message.Message], e arialog.Entry[message.Message]) error {
		return RecordDelivered(be, id, log, e)
	})
	src, _, err := be.CreateForm("", patchOf(map[string]string{"gone": `"soon"`, "kept": `"same"`, "moved": `"old"`}))
	require.NoError(t, err)
	churn := func(from, n int) {
		for i := from; i < from+n; i++ {
			_, err := be.ApplyForm(src, patchOf(map[string]string{"churn": fmt.Sprintf(`"%d %s"`, i, strings.Repeat("x", 1024))}))
			require.NoError(t, err)
		}
	}
	churn(0, 10)
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	require.NoError(t, err)
	decl, err := be.StudyForm(aria, src, nil)
	require.NoError(t, err)
	be.SetObservedForms(aria, decl.Studies)
	log, err := be.OpenFigIR(aria)
	require.NoError(t, err)
	before := appendRecord(t, log, message.RoleInput)

	_, err = be.ApplyForm(src, form.Build(form.Snapshot{}, nil, []string{"gone"}))
	require.NoError(t, err)
	churn(10, 200)
	_, err = be.ApplyForm(src, patchOf(map[string]string{"moved": `"new"`}))
	require.NoError(t, err)
	be.Store().FlushSyncs()
	merged, err := be.MergeForms(context.Background(), false, 0)
	require.NoError(t, err)
	require.Len(t, merged, 1)

	row := func() (arialog.Entry[message.Message], map[string]livedoc.FormDelta) {
		e := appendRecord(t, log, message.RoleOutput)
		rows, err := be.OpenStudyDeltas(aria)
		require.NoError(t, err)
		r, ok := rows.Lookup(e.LT)
		require.True(t, ok)
		var ds map[string]livedoc.FormDelta
		require.NoError(t, json.Unmarshal(r.Payload[0], &ds))
		return e, ds
	}
	e, ds := row()
	mark := ds[livedoc.ResyncPath(src)]
	require.Equal(t, livedoc.FormResync, mark.Event)
	require.Equal(t, int(e.StudyVersions[src]-before.StudyVersions[src]), mark.Count)
	require.Equal(t, livedoc.FormRemoved, ds[src+".gone"].Event)
	require.Equal(t, `"old"`, string(ds[src+".moved"].Prev))
	require.Equal(t, `"new"`, string(ds[src+".moved"].Value))
	require.NotContains(t, ds, src+".kept")

	churn(210, 1)
	_, ds = row()
	require.NotContains(t, ds, livedoc.ResyncPath(src), "the next window is whole")
	require.Contains(t, ds, src+".churn")
}
