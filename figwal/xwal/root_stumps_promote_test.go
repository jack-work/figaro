package xwal

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// relDirs returns every directory under base, relative to base, sorted —
// the node-tree shape of a channel (excluding the base itself).
func relDirs(t *testing.T, base string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == base {
			return nil
		}
		rel, _ := filepath.Rel(base, p)
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out
}

// --- Task 1: channel registration ---

func TestAddChannel_RootOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "f")
	f, err := createTrunks(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	cleanupTrunks(t, f)
	// A stump + 2 trunks + 1 branch.
	if err := f.CreateStump("cfg@d880"); err != nil {
		t.Fatal(err)
	}
	tA, err := f.SpawnUnderStump("cfg@d880")
	if err != nil {
		t.Fatal(err)
	}
	tB, err := f.SpawnUnderStump("cfg@d880")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{`"a1"`, `"a2"`} {
		if _, _, err := f.Append(tA, 0, []byte(m), nil); err != nil {
			t.Fatal(err)
		}
	}
	branch, err := f.ForkTail(tA) // tA continues; branch is a new alternative
	if err != nil {
		t.Fatal(err)
	}

	// The translations channel does not exist yet (lazy add).
	irDirs := relDirs(t, filepath.Join(dir, "ir"))

	// Register the channel (note the slashed name).
	const ch = "translations/anthropic"
	x, err := Open(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	if err := x.addChannel(ChannelSpec{Name: ch, Kind: ChannelLog}); err != nil {
		t.Fatalf("add channel: %v", err)
	}
	x.Close()

	// Adding a channel writes no node directory, however many nodes exist:
	// the cost of a new channel must not grow with the store.
	if chDirs := relDirs(t, filepath.Join(dir, ch)); len(chDirs) != 0 {
		t.Fatalf("adding a channel wrote node directories %v; ir has %v", chDirs, irDirs)
	}

	// A write to each trunk lands in its own node and reads back (prefix
	// read-through: the empty inherited prefix resolves up the chain).
	for _, tr := range []TrunkID{tA, tB, branch} {
		xw, err := f.Head(tr)
		if err != nil {
			t.Fatalf("head %s: %v", tr, err)
		}
		lt := channelTail(xw, "ir")
		chLT, err := xw.Append(ch, lt, []byte(`["translated"]`), nil)
		if err != nil {
			xw.Close()
			t.Fatalf("append translation on %s: %v", tr, err)
		}
		// The write lands in this trunk's own node (nothing inherited: own
		// range starts at channel-LT 1) and reads back through the handle.
		if chLT != 1 {
			t.Errorf("trunk %s: first translation landed at chLT %d, want 1", tr, chLT)
		}
		_, p, rerr := xw.Read(ch, chLT)
		xw.Close()
		if rerr != nil {
			t.Fatalf("read translation on %s: %v", tr, rerr)
		}
		if string(p) != `["translated"]` {
			t.Fatalf("trunk %s translation round-trip = %q", tr, p)
		}
	}
}

func channelTail(x *XWAL, name string) uint64 {
	for _, c := range x.Channels() {
		if c.Name == name {
			return c.Last
		}
	}
	return 0
}

// A node that predates a reducible channel folds from the Initial state.
func TestAddChannel_Reducible(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "f")
	f, conv := seedTrunk(t, dir)
	f.Append(conv, 0, []byte(`"u1"`), nil)

	x, err := Open(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	if err := x.addChannel(ChannelSpec{Name: "scratch", Kind: ChannelReducible, Reducer: "jsonmerge"}); err != nil {
		t.Fatalf("add reducible: %v", err)
	}
	x.Close()

	// The conversation head can fold + append to the new reducible channel.
	xw, err := f.Head(conv)
	if err != nil {
		t.Fatal(err)
	}
	defer xw.Close()
	if _, err := xw.Append("scratch", channelTail(xw, "ir"), []byte(`{"set":{"k":"v"}}`), nil); err != nil {
		t.Fatalf("append to a new reducible channel: %v", err)
	}
	st, err := xw.StateAt("scratch", channelTail(xw, "scratch"))
	if err != nil {
		t.Fatalf("StateAt new reducible channel: %v", err)
	}
	if string(st) != `{"k":"v"}` {
		t.Fatalf("folded reducible state = %s, want {\"k\":\"v\"}", st)
	}
}

// A fork AFTER a slashed channel was lazily added must joint-fork that
// channel too (keeping the tree mirrored, no stray "anthropic/anthropic"),
// and both children inherit the parent's content.
func TestAddChannel_ForkAfterFirstWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "f")
	f, conv := seedTrunkBirth(t, dir, "L@h")
	f.Append(conv, 0, []byte(`"hello"`), nil)

	const ch = "translations/anthropic"
	x, err := Open(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	if err := x.addChannel(ChannelSpec{Name: ch, Kind: ChannelLog}); err != nil {
		t.Fatal(err)
	}
	x.Close()

	// Write a translation to the conversation head.
	xw, _ := f.Head(conv)
	if _, err := xw.Append(ch, channelTail(xw, "ir"), []byte(`["xlate"]`), nil); err != nil {
		t.Fatal(err)
	}
	xw.Close()

	// Fork: the joint fork must fork the slashed channel as well.
	durableNow(t, f)
	alt, err := f.ForkTail(conv)
	if err != nil {
		t.Fatal(err)
	}

	// No stray nested dir from the slash.
	for _, p := range relDirs(t, filepath.Join(dir, ch)) {
		if filepath.Base(p) == "anthropic" {
			t.Fatalf("stray nested dir from slashed channel name: %q", p)
		}
	}
	// The channel holds the node that wrote and the fork of it, nothing else.
	if got := relDirs(t, filepath.Join(dir, ch)); len(got) != 2 {
		t.Fatalf("channel nodes after write and fork: %v, want the writer and its fork", got)
	}
	// Both the continuation and the alternative inherit the translation.
	for _, tr := range []TrunkID{conv, alt} {
		h, err := f.Head(tr)
		if err != nil {
			t.Fatalf("head %s: %v", tr, err)
		}
		_, p, rerr := h.Read(ch, 1) // inherited entry at channel-LT 1
		h.Close()
		if rerr != nil || string(p) != `["xlate"]` {
			t.Fatalf("trunk %s did not inherit translation: p=%q err=%v", tr, p, rerr)
		}
	}
}

// --- Task 2: root & stumps (boundary semantics) ---

func TestStumps_OwnerAndBoundary(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "f")
	f, conv := seedTrunkBirth(t, dir, "cfg@d880")
	f.Append(conv, 0, []byte(`"u1"`), nil)

	// Owner of the genesis LT is the root; the birth LT is the stump.
	if o, _ := f.Owner(conv, 1); !o.IsRoot {
		t.Fatalf("LT1 owner = %+v, want root", o)
	}
	if o, _ := f.Owner(conv, 2); o.Stump != "cfg@d880" {
		t.Fatalf("LT2 owner = %+v, want stump", o)
	}
	// A second conversation under the same stump shares the birth prefix.
	conv2, err := f.SpawnUnderStump("cfg@d880")
	if err != nil {
		t.Fatal(err)
	}
	x, _ := f.Head(conv2)
	if _, p, _ := x.Read("ir", 2); string(p) != `"loadout-birth"` {
		x.Close()
		t.Fatalf("conv2 did not inherit the stump birth: %q", p)
	}
	x.Close()
	// A loadoutless trunk directly under the root, and reopen survives.
	rootTrunk, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := openTrunks(dir, trunksCfg())
	cleanupTrunks(t, r2)
	if ti := findTrunk(r2.List(), rootTrunk); ti == nil || ti.Stump != "" {
		t.Fatalf("loadoutless trunk should have no stump: %+v", ti)
	}
	if ti := findTrunk(r2.List(), conv); ti == nil || ti.Stump != "cfg@d880" {
		t.Fatalf("conv should be rooted at its stump: %+v", ti)
	}
}

func findTrunk(infos []TrunkInfo, id TrunkID) *TrunkInfo {
	for i := range infos {
		if infos[i].ID == id {
			return &infos[i]
		}
	}
	return nil
}

// --- Task 3: Promote ---
