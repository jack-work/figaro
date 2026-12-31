package angelus_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/toolcgroup"
)

type localRig struct {
	grantRig
	box servedBox
	p   *roundsProvider
}

func newLocalRig(t *testing.T, extra string, rounds ...string) localRig {
	t.Helper()
	sb := serveBox(t)
	p := &roundsProvider{rounds: rounds, turns: make(chan []string, 4)}
	cfg := fmt.Sprintf("[sandbox]\nlocal_tools = false\n[sandbox.boxes.local]\nexec = %q\n%s", sb.sock, extra)
	r := newRigProviding(t, grantPolicy, cfg, func(string, provider.Knobs) (provider.Provider, error) { return p, nil }, thatWakesFigaros)
	return localRig{grantRig: r, box: sb, p: p}
}

func (r localRig) turn(t *testing.T, id string) []string {
	return twoBoxes{grantRig: r.grantRig, p: r.p}.turn(t, id)
}

// A daemon under its own user has no "this machine as me" of its own. The
// figaros that name no sandbox mean the owner's user all the same: they run
// in the box named local, in the directory they were in, and nothing is
// written on their forms, so a daemon that is the owner again needs no undo.
func TestAFigaroNamingNoSandboxRunsInBoxLocalWhereItWas(t *testing.T) {
	r := newLocalRig(t, "", "pwd")
	was := filepath.Join(r.box.ws, "was")
	require.NoError(t, os.Mkdir(was, 0o755))
	for name, sandbox := range map[string]any{"unset": nil, "local": "local"} {
		t.Run(name, func(t *testing.T) {
			out, err := r.create(asOwner(), "mock")
			require.NoError(t, err)
			keys := map[string]any{"system.cwd": was}
			if sandbox != nil {
				keys["system.sandbox"] = sandbox
			}
			_, err = r.h[rpc.MethodSet](asOwner(), withAria(t, out.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, keys)}))
			require.NoError(t, err)
			ranIn(t, r.turn(t, out.FigaroID), was)
			snap, err := r.backend.FormState(out.FigaroID)
			require.NoError(t, err)
			require.Equal(t, was, *snap.Lookup("system.cwd"))
			if sandbox == nil {
				require.Nil(t, snap.Lookup("system.sandbox"))
			}
		})
	}
}

// The daemon may not look into the owner's home, so it cannot say whether the
// directory a figaro is born in is there; the box can.
func TestABirthForBoxLocalKeepsACwdTheDaemonCannotSee(t *testing.T) {
	r := newLocalRig(t, "")
	raw := []byte(`{"outfits":["mock"],"cwd":"/home/owner/not/seen/here"}`)
	out, err := r.h[rpc.MethodCreate](asOwner(), raw)
	require.NoError(t, err)
	snap, err := r.backend.FormState(out.(rpc.CreateResponse).FigaroID)
	require.NoError(t, err)
	require.Equal(t, "/home/owner/not/seen/here", *snap.Lookup("system.cwd"))
}

func TestABirthForAnotherBoxStillLeavesTheHostsCwdBehind(t *testing.T) {
	judge := serveBox(t)
	r := newLocalRig(t, fmt.Sprintf("[sandbox.boxes.judge]\nexec = %q\n", judge.sock), "pwd")
	out, err := r.create(asOwner(), "judged")
	require.NoError(t, err)
	snap, err := r.backend.FormState(out.FigaroID)
	require.NoError(t, err)
	require.Nil(t, snap.Lookup("system.cwd"))
	ranIn(t, r.turn(t, out.FigaroID), judge.ws)
}

func TestAKillEndsWhatTheFigaroLeftRunningInBoxLocal(t *testing.T) {
	wrote := filepath.Join(t.TempDir(), "pid")
	r := newLocalRig(t, "", fmt.Sprintf("bg:echo $$ > %q; exec sleep 300", wrote))
	out, err := r.create(asOwner(), "mock")
	require.NoError(t, err)
	r.turn(t, out.FigaroID)
	var pids []int
	eventually(t, 10*time.Second, "the session wrote its pid", func() bool {
		pids = readPids(t, wrote)
		return len(pids) == 1
	})
	require.False(t, pidGone(pids[0], 100*time.Millisecond))
	twoBoxes{grantRig: r.grantRig}.kill(t, out.FigaroID)
	require.True(t, pidGone(pids[0], 5*time.Second), "the session outlived its figaro")
}

func TestToolsOfBoxLocalNeedACgroupThatNamesTheirFigaro(t *testing.T) {
	r := newLocalRig(t, "")
	r.a.ToolCgroups = toolcgroup.NewRegistry()
	_, err := r.create(asOwner(), "mock")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "Delegate=yes"), err)
}
