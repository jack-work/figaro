package angelus_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/figaro/wire"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/sdk"
)

// forkWarnings keeps the attributes of each warning a fork gives.
type forkWarnings struct {
	slog.Handler
	mu   sync.Mutex
	said []map[string]string
}

func (w *forkWarnings) Enabled(context.Context, slog.Level) bool { return true }

func (w *forkWarnings) WithAttrs([]slog.Attr) slog.Handler { return w }

func (w *forkWarnings) WithGroup(string) slog.Handler { return w }

func (w *forkWarnings) Handle(_ context.Context, r slog.Record) error {
	if r.Level != slog.LevelWarn || !strings.HasPrefix(r.Message, "fork: the parent studies a form that is gone") {
		return nil
	}
	said := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		said[a.Key] = a.Value.String()
		return true
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	w.said = append(w.said, said)
	return nil
}

func (w *forkWarnings) take() []map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	said := w.said
	w.said = nil
	return said
}

// failingStudies is a store on which one form cannot be read, or the store
// cannot be asked whether a form is gone.
type failingStudies struct {
	*store.XwalBackend
	unread  atomic.Pointer[string]
	unasked atomic.Bool
}

func (f *failingStudies) StudyForm(observer, source string, keys []string) (store.StudyDecl, error) {
	if id := f.unread.Load(); id != nil && *id == source {
		return store.StudyDecl{}, errors.New("input/output error")
	}
	return f.XwalBackend.StudyForm(observer, source, keys)
}

func (f *failingStudies) Vanished(id string) (bool, error) {
	if f.unasked.Load() {
		return false, errors.New("a marker cannot be read")
	}
	return f.XwalBackend.Vanished(id)
}

type goneStudyCase struct {
	acli   *sdk.Angelus
	ctx    context.Context
	be     *failingStudies
	warned *forkWarnings
	parent string
	pc     *studyClient
}

func goneStudyFixture(t *testing.T) goneStudyCase {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir+"/outfits", 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "outfits", "mock.toml"), []byte("[system]\nprovider = \"mock\"\nmodel = \"mock-model\"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("default_outfit = \"mock\"\n"), 0o600))
	c := goneStudyCase{warned: &forkWarnings{}}
	before := slog.Default()
	slog.SetDefault(slog.New(c.warned))
	t.Cleanup(func() { slog.SetDefault(before) })
	r := &studyRenderer{seen: map[string][]string{}}
	tree := t.TempDir()
	a, acli, ctx, _ := daemonWithProvider(t, dir, func(a *angelus.Angelus, b *store.XwalBackend) {
		require.NoError(t, wire.Install(b.Store(), tree, wire.Capabilities{Trunks: true}))
		c.be = &failingStudies{XwalBackend: b}
		a.Backend = c.be
	}, func() provider.Provider { return r })
	c.acli, c.ctx = acli, ctx
	c.parent = c.figaro(t)
	c.pc = dialNode(t, a, c.parent)
	return c
}

func (c goneStudyCase) figaro(t *testing.T) string {
	t.Helper()
	born, err := c.acli.Create(c.ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	return born.FigaroID
}

func (c goneStudyCase) form(t *testing.T) string {
	t.Helper()
	f, err := c.acli.FormCreate(c.ctx, "", nil, rawPatch(map[string]string{"issue": `"135"`, "private": `"p"`}))
	require.NoError(t, err)
	return f.FormID
}

func (c goneStudyCase) study(t *testing.T, id string, keys ...string) {
	t.Helper()
	_, err := c.pc.c.Study(c.ctx, id, keys...)
	require.NoError(t, err)
}

// goneForms are the two ways a form a board names can be gone: no node of it,
// as a store from before 0.105.0 leaves behind, and the husk a delete keeps
// while somebody studies it. Each puts the study on the parent's board now and
// returns what takes the form away.
var goneForms = map[string]func(t *testing.T, c goneStudyCase) (id string, takeAway func()){
	"no node": func(t *testing.T, c goneStudyCase) (string, func()) {
		const id = "@4b5ef352865dbdd0db4cc356b594afb1"
		snap, err := c.be.FormState(c.parent)
		require.NoError(t, err)
		_, err = c.be.ApplyFormPrivileged(c.parent, form.Build(snap, map[string]json.RawMessage{
			form.StudyPath(id): json.RawMessage("true"), form.StudyGlobPath(id, form.WholeFormGlob): json.RawMessage("true"),
		}, nil))
		require.NoError(t, err)
		return id, func() {}
	},
	"a husk": func(t *testing.T, c goneStudyCase) (string, func()) {
		id := c.form(t)
		c.study(t, id)
		_, err := c.be.StudyForm(c.figaro(t), id, nil)
		require.NoError(t, err)
		return id, func() {
			_, err := c.acli.Kill(c.ctx, rpc.KillRequest{FigaroID: id, Now: true})
			require.NoError(t, err)
			require.True(t, c.be.IsHusk(id), "the deleted form is not kept as a husk")
		}
	},
}

func (c goneStudyCase) studiesOf(t *testing.T, id string) (form.Snapshot, []string) {
	t.Helper()
	snap, err := c.be.FormState(id)
	require.NoError(t, err)
	return snap, figaro.StudiesFromSnapshot(snap)
}

func (c goneStudyCase) figaros(t *testing.T) []string {
	t.Helper()
	list, err := c.acli.List(c.ctx)
	require.NoError(t, err)
	var ids []string
	for _, f := range list.Figaros {
		ids = append(ids, f.ID)
	}
	return ids
}

// A board may name a form that is gone. A fork that carries the parent's live
// studies, and so a succession, is born without that one and says so; the
// others it studies, with their keys.
func TestAForkWithLiveStudiesPassesOverAFormThatIsGone(t *testing.T) {
	for name, gone := range goneForms {
		t.Run(name, func(t *testing.T) {
			c := goneStudyFixture(t)
			early, narrow := c.form(t), c.form(t)
			c.study(t, early)
			c.pc.turn(t, c.ctx, "turn one")
			c.pc.turn(t, c.ctx, "turn two")
			c.study(t, narrow, "issue")
			lost, takeAway := gone(t, c)
			c.pc.turn(t, c.ctx, "turn three")
			takeAway()
			_, held := c.studiesOf(t, c.parent)
			require.ElementsMatch(t, []string{early, lost, narrow}, held, "the parent's board does not name the gone form")

			requireBorn := func(what string, req rpc.ForkRequest) {
				t.Helper()
				c.warned.take()
				out, err := c.acli.ForkWith(c.ctx, req)
				require.NoError(t, err, what)
				snap, studies := c.studiesOf(t, out.Alternative)
				studies = slices.DeleteFunc(studies, func(id string) bool { return id == req.Seat })
				require.ElementsMatch(t, []string{early, narrow}, studies, what)
				require.Equal(t, []string{"issue"}, form.StudyKeys(snap, narrow), what)
				require.Equal(t, []map[string]string{{"child": out.Alternative, "parent": c.parent, "form": lost}}, c.warned.take(), what)
			}
			requireBorn("a fork", rpc.ForkRequest{FigaroID: c.parent, AtTurn: 2, Studies: rpc.ForkStudiesLive})
			seat, err := c.acli.FormCreate(c.ctx, "", nil, rawPatch(map[string]string{"name": `"seat"`, "target-aria": `"` + c.parent + `"`}))
			require.NoError(t, err)
			requireBorn("a succession", rpc.ForkRequest{
				FigaroID: c.parent, AtTurn: 2, Studies: rpc.ForkStudiesLive, Seat: seat.FormID, Abdicates: true, RetireTTL: 10 * time.Minute,
			})
		})
	}
}

// A form that could not be read is not gone, and neither is one the store
// cannot be asked about: the fork is refused, and nothing of it is left.
func TestAForkIsRefusedWhenAStudyCannotBeRead(t *testing.T) {
	c := goneStudyFixture(t)
	c.pc.turn(t, c.ctx, "turn one")
	c.pc.turn(t, c.ctx, "turn two")
	unread := c.form(t)
	c.study(t, unread)
	c.pc.turn(t, c.ctx, "turn three")
	req := rpc.ForkRequest{FigaroID: c.parent, AtTurn: 2, Studies: rpc.ForkStudiesLive}
	before := c.figaros(t)

	c.be.unread.Store(&unread)
	_, err := c.acli.ForkWith(c.ctx, req)
	require.ErrorContains(t, err, "study "+unread+": input/output error")
	require.ElementsMatch(t, before, c.figaros(t), "the refused fork left somebody behind")

	c.be.unread.Store(nil)
	lost, _ := goneForms["no node"](t, c)
	c.be.unasked.Store(true)
	_, err = c.acli.ForkWith(c.ctx, req)
	require.ErrorContains(t, err, "study "+lost)
	require.ElementsMatch(t, before, c.figaros(t), "the refused fork left somebody behind")
	require.Empty(t, c.warned.take())

	c.be.unasked.Store(false)
	_, err = c.acli.ForkWith(c.ctx, req)
	require.NoError(t, err, "control: the same fork, once the store answers")
}

// The cut held the gone form and the parent has dropped it since: the child
// drops it too, a husk as well as a form without a node.
func TestAForkDropsAGoneFormItsParentDropped(t *testing.T) {
	for name, gone := range goneForms {
		t.Run(name, func(t *testing.T) {
			c := goneStudyFixture(t)
			kept := c.form(t)
			c.study(t, kept)
			lost, takeAway := gone(t, c)
			c.pc.turn(t, c.ctx, "turn one")
			c.pc.turn(t, c.ctx, "turn two")
			c.pc.turn(t, c.ctx, "turn three")
			takeAway()
			_, err := c.be.DropForm(c.parent, lost)
			require.NoError(t, err)

			cut, err := c.acli.ForkWith(c.ctx, rpc.ForkRequest{FigaroID: c.parent, AtTurn: 2, Studies: rpc.ForkStudiesAtCut})
			require.NoError(t, err)
			_, studies := c.studiesOf(t, cut.Alternative)
			require.ElementsMatch(t, []string{kept, lost}, studies, "control: the cut does not hold the gone form")

			live, err := c.acli.ForkWith(c.ctx, rpc.ForkRequest{FigaroID: c.parent, AtTurn: 2, Studies: rpc.ForkStudiesLive})
			require.NoError(t, err)
			_, studies = c.studiesOf(t, live.Alternative)
			require.Equal(t, []string{kept}, studies)
			require.Empty(t, c.warned.take())
		})
	}
}
