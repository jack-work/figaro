package angelus_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/figaro/wire"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

func boardInTheOldShape(t *testing.T, be *store.XwalBackend, id, whole, narrow string, keys ...string) {
	t.Helper()
	snap, err := be.FormState(id)
	require.NoError(t, err)
	lists := map[string]json.RawMessage{}
	studies := []string{narrow}
	if whole != "" {
		studies = append(studies, whole)
	}
	for k, v := range map[string]any{store.StudiesKey: studies, form.StudyKeysKey + "." + narrow: keys} {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		lists[k] = raw
	}
	_, err = be.ApplyFormPrivileged(id, form.Build(snap, lists, nil))
	require.NoError(t, err)
}

func keyAtTheHead(t *testing.T, be *store.XwalBackend, id string) {
	t.Helper()
	snap, err := be.FormState(id)
	require.NoError(t, err)
	keyed, _ := form.StudiesKeyed(snap)
	require.False(t, keyed.IsIdentity())
	_, err = be.ApplyFormPrivileged(id, keyed)
	require.NoError(t, err)
}

// 'fork <seat>:N' and 'succeed --turn N' cut where the board still held its
// studies as lists: the child studies what the parent did, and is told.
func TestAForkAtATurnFromBeforeTheUpgradeStudiesAndIsTold(t *testing.T) {
	dir, tree := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(dir+"/outfits", 0o700))
	require.NoError(t, os.WriteFile(dir+"/outfits/mock.toml", []byte("[system]\nprovider = \"mock\"\nmodel = \"mock-model\"\n"), 0o600))
	require.NoError(t, os.WriteFile(dir+"/config.toml", []byte("default_outfit = \"mock\"\n"), 0o600))
	r := &studyRenderer{seen: map[string][]string{}}
	a, acli, ctx, _ := daemonWithProvider(t, dir, func(_ *angelus.Angelus, b *store.XwalBackend) {
		require.NoError(t, wire.Install(b.Store(), tree, wire.Capabilities{Trunks: true}))
	}, func() provider.Provider { return r })
	be := a.Backend.(*store.XwalBackend)
	born, err := acli.Create(ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	parent := born.FigaroID
	pc := dialNode(t, a, parent)
	made := func() string {
		f, err := acli.FormCreate(ctx, "", nil, rawPatch(map[string]string{"issue": `"135"`, "private": `"p"`}))
		require.NoError(t, err)
		return f.FormID
	}
	whole, narrow := made(), made()
	boardInTheOldShape(t, be, parent, whole, narrow, "issue")
	pc.turn(t, ctx, "turn one")
	pc.turn(t, ctx, "turn two")
	keyAtTheHead(t, be, parent)
	pc.turn(t, ctx, "turn three")

	for _, mode := range []rpc.ForkStudies{rpc.ForkStudiesAtCut, rpc.ForkStudiesLive} {
		out, err := acli.ForkWith(ctx, rpc.ForkRequest{FigaroID: parent, AtTurn: 2, Studies: mode})
		require.NoError(t, err, "studies %q", mode)
		f, err := acli.Form(ctx, out.Alternative)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{whole, narrow}, figaro.StudiesFromSnapshot(f.Snapshot), "studies %q", mode)
		require.Equal(t, []string{"issue"}, form.StudyKeys(f.Snapshot, narrow), "studies %q", mode)
		require.Nil(t, form.StudyKeys(f.Snapshot, whole), "studies %q", mode)

		child := dialNode(t, a, out.Alternative)
		child.turn(t, ctx, "first")
		mark := fmt.Sprintf("mode-%s", mode)
		for _, id := range []string{whole, narrow} {
			snap, err := be.FormState(id)
			require.NoError(t, err)
			_, err = be.ApplyForm(id, form.Build(snap, map[string]json.RawMessage{
				"issue": json.RawMessage(`"` + mark + `"`), "private": json.RawMessage(`"hidden-` + mark + `"`),
			}, nil))
			require.NoError(t, err)
		}
		child.turn(t, ctx, "second")
		require.Contains(t, strings.Join(r.blocks(out.Alternative, "study:"+whole), "\n"), "hidden-"+mark)
		told := strings.Join(r.blocks(out.Alternative, "study:"+narrow), "\n")
		require.Contains(t, told, mark)
		require.NotContains(t, told, "hidden-"+mark)
	}

	out, err := acli.ForkWith(ctx, rpc.ForkRequest{FigaroID: parent, AtTurn: 2, Studies: rpc.ForkStudiesNone})
	require.NoError(t, err)
	f, err := acli.Form(ctx, out.Alternative)
	require.NoError(t, err)
	require.Empty(t, figaro.StudiesFromSnapshot(f.Snapshot))

	seat, err := acli.FormCreate(ctx, "", nil, rawPatch(map[string]string{"name": `"seat"`, "target-aria": `"` + parent + `"`}))
	require.NoError(t, err)
	heir, err := acli.ForkWith(ctx, rpc.ForkRequest{
		FigaroID: parent, AtTurn: 2, Studies: rpc.ForkStudiesLive, Seat: seat.FormID, Abdicates: true, RetireTTL: 10 * time.Minute,
	})
	require.NoError(t, err, "a succession at a turn from before the upgrade")
	f, err = acli.Form(ctx, heir.Alternative)
	require.NoError(t, err)
	require.Contains(t, figaro.StudiesFromSnapshot(f.Snapshot), narrow)
	require.Contains(t, figaro.StudiesFromSnapshot(f.Snapshot), whole)
}

func TestAForkAtATurnFromBeforeTheUpgradeDropsWhatItMayNotRead(t *testing.T) {
	r := newLineageRig(t, "")
	made, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"top": "x"})})
	require.NoError(t, err)
	f := made.(rpc.FormCreateResponse).FormID
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"*:aria:self"}})
	be := r.backend
	log, err := be.OpenFigIR(r.child)
	require.NoError(t, err)
	say := func(turn uint64) uint64 {
		var last uint64
		for _, role := range []message.Role{message.RoleInput, message.RoleOutput} {
			e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: role, TurnID: turn, Content: []message.Content{message.TextContent("x")}}})
			require.NoError(t, err)
			last = e.LT
		}
		return last
	}
	boardInTheOldShape(t, be, r.child, "", f, "top")
	cut := say(1)
	say(2)
	keyAtTheHead(t, be, r.child)
	say(3)
	studies := func(at uint64) []string {
		out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: r.child, AtLT: at})
		require.NoError(t, err)
		snap, err := be.FormState(out.(rpc.ForkResponse).Alternative)
		require.NoError(t, err)
		_, err = form.ReadStudies(snap)
		require.NoError(t, err, "the child's studies are kept in the old shape, and no check reads them")
		return figaro.StudiesFromSnapshot(snap)
	}
	require.Empty(t, studies(0), "control: a fork at the head drops the study it may not read")
	require.Empty(t, studies(cut), "a fork cut before the upgrade keeps a study it may not read")
}
