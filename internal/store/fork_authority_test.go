package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type syncGate struct {
	mu     sync.Mutex
	aria   string
	closed chan struct{}
}

func (g *syncGate) hold(aria string) {
	g.mu.Lock()
	held, wait := g.aria == aria, g.closed
	g.mu.Unlock()
	if held {
		<-wait
	}
}

func (g *syncGate) shut(aria string) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.aria, g.closed = aria, make(chan struct{})
	open := g.closed
	return func() { close(open) }
}

func gatedBackend(t *testing.T, root string) (*XwalBackend, *syncGate) {
	t.Helper()
	gate := &syncGate{}
	be, err := NewXwalBackend(root, 0, DelayingSyncs(gate.hold))
	require.NoError(t, err)
	return be, gate
}

func gatedConversation(t *testing.T) (*XwalBackend, *syncGate, string, arialog.Log[message.Message]) {
	t.Helper()
	be, gate := gatedBackend(t, t.TempDir())
	t.Cleanup(func() { be.Close() })
	id, _, err := be.ForkWith("", 0, birth("p"))
	require.NoError(t, err)
	log, err := be.OpenFigIR(id)
	require.NoError(t, err)
	return be, gate, id, log
}

func applyTB(t *testing.T, be *XwalBackend, id string, set map[string]string, drop ...string) {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range set {
		raw[k] = json.RawMessage(v)
	}
	snap, err := be.FormState(id)
	require.NoError(t, err)
	_, err = be.ApplyFormPrivileged(id, form.Build(snap, raw, drop))
	require.NoError(t, err)
}

var widerBoard = map[string]string{
	"system.sandbox":             `"local"`,
	"system.scopes":              `["figaro:*"]`,
	"system.ttl":                 `"0"`,
	"system.tools":               `["bash","edit"]`,
	"runtime.sandbox_bound":      `"local"`,
	"system.fanout.max_children": `3`,
}

var narrowedBoard = map[string]string{
	"system.sandbox":   `"box1"`,
	"system.scopes":    `["figaro:read"]`,
	"system.ttl":       `"10m"`,
	"system.keepalive": `"1h"`,
	"mantra":           `"plain, left out by design"`,
}

func requireNarrowChild(t *testing.T, be *XwalBackend, child string) {
	t.Helper()
	cst, err := be.FormState(child)
	require.NoError(t, err)
	for _, k := range []string{"system.sandbox", "system.scopes", "system.ttl", "system.keepalive"} {
		raw, ok := cst.Get(k)
		require.True(t, ok, "the child lacks the parent's acked %s", k)
		require.JSONEq(t, narrowedBoard[k], string(raw), k)
	}
	for _, k := range []string{"system.tools", "runtime.sandbox_bound", "system.fanout.max_children"} {
		_, ok := cst.Get(k)
		require.False(t, ok, "the child kept %s, which the parent removed before the fork", k)
	}
}

func narrowInTheWindow(t *testing.T, be *XwalBackend, gate *syncGate, parent string) {
	t.Helper()
	applyTB(t, be, parent, widerBoard)
	be.store.FlushSyncs()
	t.Cleanup(gate.shut(parent))
	applyTB(t, be, parent, narrowedBoard, "system.tools", "runtime.sandbox_bound", "system.fanout.max_children")
}

func TestAHeadForkInsideTheSyncBudgetTakesTheParentsResidentAuthority(t *testing.T) {
	be, gate, parent, _ := gatedConversation(t)
	narrowInTheWindow(t, be, gate, parent)

	cwd := form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.cwd": json.RawMessage(`"/child"`)}, nil)
	child, _, err := be.ForkWith(parent, 0, cwd)
	require.NoError(t, err)

	requireNarrowChild(t, be, child)
	cst, _ := be.FormState(child)
	got, _ := cst.Get("system.cwd")
	require.JSONEq(t, `"/child"`, string(got), "the caller's birth patch lands on top of the parent's authority")
	_, plain := cst.Get("mantra")
	require.False(t, plain, "plain keys keep the durable-tail rule")
}

func TestAnInteriorForkCutAfterANarrowingInsideTheSyncBudgetTakesItAtTheCut(t *testing.T) {
	be, gate, parent, log := gatedConversation(t)
	for i := 0; i < 6; i++ {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	narrowInTheWindow(t, be, gate, parent)
	for i := 6; i < 9; i++ {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}

	child, _, err := be.ForkWith(parent, 10, birth("c"))
	require.NoError(t, err)
	requireNarrowChild(t, be, child)
}

func requireWideChild(t *testing.T, be *XwalBackend, child string) {
	t.Helper()
	cst, err := be.FormState(child)
	require.NoError(t, err)
	for _, k := range []string{"system.sandbox", "system.scopes", "system.ttl", "system.tools"} {
		raw, ok := cst.Get(k)
		require.True(t, ok, "the child lacks %s as it stood at the cut", k)
		require.JSONEq(t, widerBoard[k], string(raw), "an interior fork takes %s as it stood at the cut", k)
	}
}

func TestAnInteriorForkCutBeforeANarrowingKeepsTheFormAsItStoodAtTheCut(t *testing.T) {
	be, gate, parent, log := gatedConversation(t)
	applyTB(t, be, parent, widerBoard)
	for i := 0; i < 6; i++ {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	be.store.FlushSyncs()
	t.Cleanup(gate.shut(parent))
	applyTB(t, be, parent, narrowedBoard, "system.tools", "runtime.sandbox_bound", "system.fanout.max_children")
	for i := 6; i < 9; i++ {
		put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}

	child, _, err := be.ForkWith(parent, 4, birth("c"))
	require.NoError(t, err)
	requireWideChild(t, be, child)
}

func TestAForkOfALiveFormInsideTheSyncBudgetTakesItsResidentAuthority(t *testing.T) {
	be, gate := gatedBackend(t, t.TempDir())
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", birthPatch("form"))
	require.NoError(t, err)
	narrowInTheWindow(t, be, gate, src)

	for _, opts := range [][]BirthOption{nil, {AtRoot()}} {
		child, _, err := be.ForkWith(src, 0, birth("bound"), opts...)
		require.NoError(t, err)
		requireNarrowChild(t, be, child)
	}
	copied, _, err := be.CreateForm(src, birthPatch("copy"))
	require.NoError(t, err)
	requireNarrowChild(t, be, copied)
}

func TestAForkBornInsideTheSyncBudgetStaysNarrowAfterARestart(t *testing.T) {
	root := t.TempDir()
	be, gate := gatedBackend(t, root)
	parent, _, err := be.ForkWith("", 0, birth("p"))
	require.NoError(t, err)
	src, _, err := be.CreateForm("", birthPatch("form"))
	require.NoError(t, err)
	var children []string
	for _, p := range []string{parent, src} {
		applyTB(t, be, p, widerBoard)
		be.store.FlushSyncs()
		open := gate.shut(p)
		applyTB(t, be, p, narrowedBoard, "system.tools", "runtime.sandbox_bound", "system.fanout.max_children")
		child, _, err := be.ForkWith(p, 0, birth("c"))
		require.NoError(t, err)
		children = append(children, child)
		if p == src {
			copied, _, err := be.CreateForm(src, birthPatch("copy"))
			require.NoError(t, err)
			children = append(children, copied)
		}
		open()
	}
	be.store.FlushSyncs()
	require.NoError(t, be.Close())

	again, err := NewXwalBackend(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { again.Close() })
	for _, child := range children {
		requireNarrowChild(t, again, child)
	}
}

func TestAForkInsideTheSyncBudgetGainsNoRoleOrIdentityFromTheResidentBoard(t *testing.T) {
	be, gate := gatedBackend(t, t.TempDir())
	t.Cleanup(func() { be.Close() })
	role, _, err := be.CreateForm("", birthPatch("role"))
	require.NoError(t, err)
	holder := mustNewAriaTB(t, be)
	applyTB(t, be, role, map[string]string{"name": `"before"`})
	be.store.FlushSyncs()
	t.Cleanup(gate.shut(role))
	applyTB(t, be, role, map[string]string{
		targetAriaKey:    fmt.Sprintf("%q", holder),
		"name":           `"after"`,
		"role-name":      `"Seat"`,
		"system.sandbox": `"box1"`,
	})

	child, _, err := be.ForkWith(role, 0, birth("fork"))
	require.NoError(t, err)
	cst, err := be.FormState(child)
	require.NoError(t, err)
	_, pointer := cst.Get(targetAriaKey)
	require.False(t, pointer, "a fork of a role form must not gain a pointer at the holder")
	_, roleName := cst.Get("role-name")
	require.False(t, roleName, "identity keys never come from the resident board")
	name, _ := cst.Get("name")
	require.JSONEq(t, `"before"`, string(name), "identity keys keep the durable-tail rule")
	sb, _ := cst.Get("system.sandbox")
	require.JSONEq(t, `"box1"`, string(sb), "authority still comes from the resident board")
}

func TestAForkOutsideTheSyncBudgetWritesTheBirthPatchUnchanged(t *testing.T) {
	be, parent, _ := newConversation(t)
	applyTB(t, be, parent, widerBoard)
	be.store.FlushSyncs()
	at, err := be.FormAt(parent)
	require.NoError(t, err)

	child, _, err := be.ForkWith(parent, 0, birth("c"))
	require.NoError(t, err)
	own, err := be.FormPatchesBetween(child, at.Version, ^uint64(0))
	require.NoError(t, err)
	require.NotEmpty(t, own)
	for _, vp := range own {
		for _, e := range vp.Patch.Entries() {
			require.NotContains(t, e.Key, "system.", "a fork outside the window must not rewrite the parent's authority")
		}
	}
}

func TestAForkWithNoResidentBoardRefusesWhileTheParentsFormIsNotDurable(t *testing.T) {
	be, gate, parent, _ := gatedConversation(t)
	be.store.FlushSyncs()
	lift, err := be.authorityAtFork(parent, 0, nil)
	require.NoError(t, err, "nothing unsynced: nothing to refuse")
	require.Nil(t, lift)

	narrowInTheWindow(t, be, gate, parent)
	_, err = be.authorityAtFork(parent, 0, nil)
	require.ErrorIs(t, err, ErrParentNotDurable)
}

// A sync that failed after its write was answered is still owed. While the disk
// goes on failing the parent's last writes are not durable, and a fork that has
// no form in memory to read them from is refused, as beside a sync in flight.
func TestAForkWithNoResidentBoardRefusesAfterASyncThatFailedAndFailsAgain(t *testing.T) {
	budget := syncWaitBudget
	syncWaitBudget = 50 * time.Millisecond
	t.Cleanup(func() { syncWaitBudget = budget })
	be, parent, _ := newConversation(t)
	be.store.FlushSyncs()
	gate := make(chan struct{})
	cs := be.store.syncs.get(syncKey{aria: parent, channel: chanForm}, nil)
	cs.mu.Lock()
	whole := cs.sync
	cs.sync = func(uint64) error {
		<-gate
		return syscall.EIO
	}
	cs.mu.Unlock()
	_, err := be.ApplyForm(parent, setPatch(map[string]string{"written": "and answered"}))
	require.NoError(t, err)
	close(gate)
	be.store.FlushSyncs()
	_, err = be.authorityAtFork(parent, 0, nil)
	require.ErrorIs(t, err, ErrParentNotDurable)

	cs.mu.Lock()
	cs.sync = whole
	cs.mu.Unlock()
	_, err = be.authorityAtFork(parent, 0, nil)
	require.NoError(t, err, "the disk writes again and nothing is owed any more")
}

func TestAnInteriorForkCutInAnAncestorKeepsTheFormAsItStoodAtTheCut(t *testing.T) {
	be, gate, a, aLog := gatedConversation(t)
	applyTB(t, be, a, widerBoard)
	for i := 0; i < 6; i++ {
		put(t, aLog, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	b, _, err := be.ForkWith(a, 0, birth("b"))
	require.NoError(t, err)
	bLog, err := be.OpenFigIR(b)
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		put(t, bLog, ask(uint64(20+i), fmt.Sprintf("b%d", i)))
	}
	be.store.FlushSyncs()
	t.Cleanup(gate.shut(b))
	applyTB(t, be, b, narrowedBoard, "system.tools", "runtime.sandbox_bound", "system.fanout.max_children")

	child, _, err := be.ForkWith(b, 4, birth("c"))
	require.NoError(t, err)
	requireWideChild(t, be, child)
}

func TestARefusedForkLeavesNothingBehind(t *testing.T) {
	root := t.TempDir()
	be, gate := gatedBackend(t, root)
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", birthPatch("form"))
	require.NoError(t, err)
	be.store.FlushSyncs()
	t.Cleanup(gate.shut(src))
	applyTB(t, be, src, narrowedBoard)
	f, err := be.form(src)
	require.NoError(t, err)
	f.sealed.Store(true) // nobody copies it from memory, and it is not being deleted

	nodes := len(be.store.trunks.List())
	before, err := os.ReadDir(root)
	require.NoError(t, err)

	_, _, err = be.ForkWith(src, 0, birth("c"))
	require.ErrorIs(t, err, ErrParentNotDurable)
	require.Len(t, be.store.trunks.List(), nodes, "a refused fork leaves no node")
	after, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Equal(t, names(before), names(after), "a refused fork leaves nothing at the store root")
}

func names(es []os.DirEntry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestAForkAskedAtExactlyTheParentsTailTakesItsResidentAuthority(t *testing.T) {
	be, gate, parent, log := gatedConversation(t)
	var tail uint64
	for i := 0; i < 4; i++ {
		tail = put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
	}
	narrowInTheWindow(t, be, gate, parent)

	child, _, err := be.ForkWith(parent, tail, birth("c"))
	require.NoError(t, err)
	requireNarrowChild(t, be, child)
}

func TestACopyOfAJustRecastRoleKeepsItsDurablePointer(t *testing.T) {
	be, gate := gatedBackend(t, t.TempDir())
	t.Cleanup(func() { be.Close() })
	role, _, err := be.CreateForm("", birthPatch("role"))
	require.NoError(t, err)
	before, after := mustNewAriaTB(t, be), mustNewAriaTB(t, be)
	applyTB(t, be, role, map[string]string{targetAriaKey: fmt.Sprintf("%q", before)})
	be.store.FlushSyncs()
	t.Cleanup(gate.shut(role))
	applyTB(t, be, role, map[string]string{targetAriaKey: fmt.Sprintf("%q", after)})

	copied, _, err := be.CreateForm(role, birthPatch("copy"))
	require.NoError(t, err)
	for _, id := range []string{copied} {
		snap, err := be.FormState(id)
		require.NoError(t, err)
		got, _ := snap.Get(targetAriaKey)
		require.JSONEq(t, fmt.Sprintf("%q", before), string(got), "a copy keeps the pointer the role held durably, never the one recast in the window")
	}
}

func TestAForkDecidedAtTheTailKeepsTheNarrowingWhenTheTailMovesBeforeSpawn(t *testing.T) {
	for _, stall := range []bool{false, true} {
		t.Run(fmt.Sprintf("stall=%v", stall), func(t *testing.T) {
			be, gate, parent, log := gatedConversation(t)
			var tail uint64
			for i := 0; i < 4; i++ {
				tail = put(t, log, ask(uint64(i+1), fmt.Sprintf("a%d", i)))
			}
			applyTB(t, be, parent, widerBoard)
			be.store.FlushSyncs()
			applyTB(t, be, parent, narrowedBoard, "system.tools", "runtime.sandbox_bound", "system.fanout.max_children")
			be.store.FlushSyncs()

			lift, err := be.authorityAtFork(parent, tail, be.residentForm(parent))
			require.NoError(t, err)
			require.NotNil(t, lift)
			moved := put(t, log, ask(5, "a4"))
			require.Greater(t, moved, tail)
			be.store.FlushSyncs()
			if stall {
				t.Cleanup(gate.shut(parent))
			}

			child, _, _, err := be.store.ForkWith(parent, tail, birth("c"), be.writtenAtBirth(parent, lift, nil))
			require.NoError(t, err)
			be.dropForm(child)
			requireNarrowChild(t, be, child)
		})
	}
}

func TestAForkWhoseCutCannotBeReadIsRefusedBeforeSpawn(t *testing.T) {
	be, _, parent, _ := gatedConversation(t)
	warm := be.residentForm(parent)
	require.NotNil(t, warm)
	_, err := be.authorityAtFork("no-such-figaro", 3, warm)
	require.ErrorIs(t, err, ErrParentUnreadable, "a cut that cannot be read refuses rather than forking on the durable tail")
	require.ErrorContains(t, err, "cannot be read", "the refusal keeps its cause")
}

func TestABirthRefusedInItsWriteLeavesNoNodeEvenAfterAReopen(t *testing.T) {
	for _, failing := range []string{"the parent's board", "the inherited form", "a malformed policy"} {
		t.Run(failing, func(t *testing.T) {
			root := t.TempDir()
			be, err := NewXwalBackend(root, 0)
			require.NoError(t, err)
			parent := mustNewAriaTB(t, be)
			nodes := len(be.store.trunks.List())

			refuse := BoundBy(func(form.Snapshot) (message.Patch, error) {
				return message.Patch{}, fmt.Errorf("the bound could not read %s", failing)
			})
			_, _, err = be.ForkWith(parent, 0, birth("c"), refuse)
			require.ErrorContains(t, err, failing)
			require.Len(t, be.store.trunks.List(), nodes, "a refused birth leaves no node")
			require.NoError(t, be.Close())

			again, err := NewXwalBackend(root, 0)
			require.NoError(t, err)
			t.Cleanup(func() { again.Close() })
			require.Len(t, again.store.trunks.List(), nodes, "nor after a reopen")
		})
	}
}

const spawnCrashDir = "FIGARO_SPAWN_CRASH_DIR"

func TestACrashAfterTheSpawnBeforeTheBirthWriteLeavesNoNode(t *testing.T) {
	if dir := os.Getenv(spawnCrashDir); dir != "" {
		spawnThenDie(dir, os.Getenv(birthCrashParent))
		return
	}
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	require.NoError(t, err)
	parent := mustNewAriaTB(t, be)
	nodes := len(be.store.trunks.List())
	require.NoError(t, be.Close())

	cmd := exec.Command(os.Args[0], "-test.run=^TestACrashAfterTheSpawnBeforeTheBirthWriteLeavesNoNode$")
	cmd.Env = append(os.Environ(), spawnCrashDir+"="+dir, birthCrashParent+"="+parent)
	out, err := cmd.Output()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "the child must die inside the birth write: %s", out)
	require.Equal(t, birthCrashExit, exit.ExitCode(), "child: %s %s", out, exit.Stderr)

	again, err := NewXwalBackend(dir, 0)
	require.NoError(t, err)
	t.Cleanup(func() { again.Close() })
	require.Len(t, again.store.trunks.List(), nodes, "a spawned node is pending until its .node rename (the birth's commit, a clean close, or a fork from it); a crash before any of them leaves none")
}

func spawnThenDie(dir, parent string) {
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		os.Exit(5)
	}
	_, _, _ = be.ForkWith(parent, 0, birth("c"), BoundBy(func(form.Snapshot) (message.Patch, error) {
		os.Exit(birthCrashExit)
		return message.Patch{}, nil
	}))
	os.Exit(6)
}

func TestABoundGivenWhereNoParentCanBoundItIsRefused(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	outfit, err := be.CreateOutfit("o", birthPatch("outfit"))
	require.NoError(t, err)
	bound := BoundBy(func(form.Snapshot) (message.Patch, error) { return message.Patch{}, nil })
	nodes := len(be.store.trunks.List())
	for _, parent := range []string{"", outfit} {
		_, _, err := be.ForkWith(parent, 0, birth("c"), bound)
		require.ErrorIs(t, err, ErrBoundWithoutAParent, "parent %q", parent)
	}
	_, _, err = be.CreateForm("", birthPatch("f"), bound)
	require.ErrorIs(t, err, ErrBoundWithoutAParent)
	require.Len(t, be.store.trunks.List(), nodes, "a refused bound leaves nothing")
}

func TestAForkWhoseInheritedFormRetentionTrimmedTakesTheParentsLiveAuthority(t *testing.T) {
	checkpointEvery(t, 0, 5)
	b, err := NewXwalBackend(t.TempDir(), 64<<10)
	require.NoError(t, err)
	t.Cleanup(func() { b.Close() })
	src := newBoardForm(t, b)
	setHistoryShort(t, b, src)
	applyTB(t, b, src, widerBoard)
	patchBoard(t, b, src, 0, 400)
	applyTB(t, b, src, narrowedBoard, "system.tools", "runtime.sandbox_bound", "system.fanout.max_children")
	settleCheckpoints(t, b, src)
	retainAt(t, b, time.Now().Add(ShortHistoryKeep+time.Hour))
	b.dropForm(src)
	_, err = b.FormStateAt(src, 2)
	require.True(t, trimmedAway(err), "control: the start of the form's history is trimmed: %v", err)

	bound := func(form.Snapshot) (message.Patch, error) { return message.Patch{}, nil }
	var spec birthSpec
	b.writtenAtBirth(src, nil, bound)(&spec)
	patch, err := spec.lift(2, birth("c"))
	require.NoError(t, err, "a trimmed history is a retention slide: the fork goes on")
	live, err := b.FormState(src)
	require.NoError(t, err)
	got := form.Snapshot{}.Apply(patch)
	for _, k := range []string{"system.sandbox", "system.scopes", "system.ttl", "system.keepalive"} {
		want, _ := live.Get(k)
		have, _ := got.Get(k)
		require.JSONEq(t, string(want), string(have), "the fork takes the parent's live %s whole", k)
	}
	for _, k := range []string{"system.tools", "runtime.sandbox_bound"} {
		_, kept := got.Get(k)
		require.False(t, kept, "a key the live board lacks is not laid on: %s", k)
	}
}

func TestAForkWhoseParentCannotBeReadIsRefusedWithoutAskingForARetry(t *testing.T) {
	be, _, _, _ := gatedConversation(t)
	bound := func(form.Snapshot) (message.Patch, error) { return message.Patch{}, nil }
	var spec birthSpec
	be.writtenAtBirth("no-such-figaro", nil, bound)(&spec)
	_, err := spec.lift(1, birth("c"))
	require.ErrorIs(t, err, ErrParentUnreadable)
	require.False(t, errors.Is(err, ErrParentNotDurable), "a retry cannot help an unreadable parent")
}

func TestACorruptFormRecordIsNotTakenForTrimmedHistory(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", birthPatch("form"))
	require.NoError(t, err)
	f, err := be.form(src)
	require.NoError(t, err)
	_, head := f.Snapshot()
	_, err = be.store.trunks.Append(src, chanForm, 0, []byte("not a patch"), nil)
	require.NoError(t, err)

	_, err = f.patchesFromLog(0, head+1)
	require.Error(t, err)
	require.False(t, errors.Is(err, ErrBelowFloor), "a record that does not decode is not a floor miss: %v", err)
	require.False(t, trimmedAway(err), "so a fork over it refuses instead of proceeding as if trimmed")
}
