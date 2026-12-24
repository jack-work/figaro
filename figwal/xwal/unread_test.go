package xwal

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type unreadStore struct {
	s                    *Store
	root                 string
	parent, child, other string
	grand                string // forked from the child
	dir                  string // of the child's node
	component            Component
}

func (u unreadStore) marker() string { return filepath.Join(u.dir, nodeMarkerName) }

func (u unreadStore) mend(t *testing.T) {
	t.Helper()
	require.NoError(t, os.Chmod(u.marker(), 0o644))
}

const stagedMove = "0123abcd"

// newUnreadStore is a store opened while the marker of one fork cannot be
// read. The fork reads all but its last record from its parent, and has a fork
// of its own that reads through it. A figaro from another store is staged in
// it. meddle runs while it is closed.
func newUnreadStore(t *testing.T, meddle ...func(u unreadStore)) unreadStore {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	opts := testStoreOptions()
	opts.IdleUnload = -1
	u := unreadStore{root: t.TempDir()}
	s, err := OpenStore(u.root, opts)
	require.NoError(t, err)
	say := func(s *Store, trunk string, n int) {
		for i := range n {
			lt, err := s.Append(trunk, "ir", 0, fmt.Appendf(nil, `{"%s":%d}`, trunk, i), nil)
			require.NoError(t, err)
			_, err = s.Append(trunk, "chalkboard", lt, fmt.Appendf(nil, `{"k%d":"v"}`, i), nil)
			require.NoError(t, err)
		}
	}
	require.NoError(t, s.CreateStump("s"))
	u.parent, err = s.SpawnUnderStump("s")
	require.NoError(t, err)
	say(s, u.parent, 3)
	_, err = s.Append(u.parent, "notes", 1, []byte(`{"note":1}`), nil)
	require.NoError(t, err)
	durableNow(t, s)
	u.child, err = s.ForkTail(u.parent)
	require.NoError(t, err)
	say(s, u.child, 1)
	durableNow(t, s)
	u.grand, err = s.ForkTail(u.child)
	require.NoError(t, err)
	say(s, u.grand, 1)
	u.other, err = s.SpawnUnderRoot()
	require.NoError(t, err)
	say(s, u.other, 1)
	u.component, err = s.Component(u.other)
	require.NoError(t, err)

	opts.MintTrunkID = func(string, func(string) bool) string { return "guest" }
	from, err := OpenStore(t.TempDir(), opts)
	require.NoError(t, err)
	guest, err := from.SpawnUnderRoot()
	require.NoError(t, err)
	say(from, guest, 1)
	c, err := from.Component(guest)
	require.NoError(t, err)
	require.NoError(t, from.Close())
	_, err = s.BeginGraft(stagedMove, c)
	require.NoError(t, err)

	u.dir = s.irDir(s.head(u.child))
	require.NoError(t, s.Close())
	require.NoError(t, os.Chmod(u.marker(), 0))
	t.Cleanup(func() { _ = os.Chmod(u.marker(), 0o644) })
	for _, m := range meddle {
		m(u)
	}
	opts.MintTrunkID = nil
	u.s, err = OpenStore(u.root, opts)
	require.NoError(t, err, "one marker that cannot be read keeps every figaro down")
	t.Cleanup(func() { _ = u.s.Close() })
	return u
}

func (u unreadStore) says(t *testing.T, trunk string) []string {
	t.Helper()
	recs, err := u.s.RecordsFrom(trunk, "ir", 0, 0)
	require.NoError(t, err)
	var out []string
	for _, r := range recs {
		if string(r.Payload) == genesisMarker {
			continue
		}
		out = append(out, string(r.Payload))
	}
	return out
}

func onDisk(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		out[path] = "directory"
		if !d.IsDir() {
			body, err := os.ReadFile(path)
			out[path] = fmt.Sprintf("%q %v", body, err)
		}
		return nil
	}))
	return out
}

// Every operation that deletes, moves, trims, prunes or releases asks once, at
// its entrance, whether every marker is read. One that does not ask is red
// here: a new one belongs in this table.
func TestNothingIsTakenWhileAMarkerCannotBeRead(t *testing.T) {
	skipped := func(why string) error {
		if why == "" {
			return nil
		}
		return fmt.Errorf("%s", why)
	}
	refusedForItsOwnReason := map[string]string{
		"remove":           "live branch",
		"remove a stump":   ErrStumpHasChildren.Error(),
		"receive":          ErrTrunkExists.Error(),
		"settle what came": "move digest",
		"release":          ErrNotQuarantined.Error(),
	}
	for name, op := range map[string]func(u unreadStore) error{
		"remove":           func(u unreadStore) error { return u.s.Remove(u.parent, false) },
		"remove -r":        func(u unreadStore) error { return u.s.Remove(u.parent, true) },
		"remove another":   func(u unreadStore) error { return u.s.Remove(u.other, false) },
		"remove a stump":   func(u unreadStore) error { return u.s.RemoveStump("s") },
		"remove what left": func(u unreadStore) error { _, err := u.s.RemoveComponent(u.component, "0123abce"); return err },
		"component":        func(u unreadStore) error { _, err := u.s.Component(u.parent); return err },
		"export":           func(u unreadStore) error { _, err := u.s.Export(u.parent, "0123abcf"); return err },
		"receive":          func(u unreadStore) error { _, err := u.s.BeginGraft("0123abc0", u.component); return err },
		"settle what came": func(u unreadStore) error {
			g, err := u.s.OpenGraft(stagedMove)
			if err != nil {
				return err
			}
			return g.Commit("no digest")
		},
		"reparent": func(u unreadStore) error { return u.s.Reparent(u.s.head(u.other), u.s.head(u.parent)) },
		"detach":   func(u unreadStore) error { return u.s.Detach(u.s.head(u.parent)) },
		"trim": func(u unreadStore) error {
			_, err := u.s.RetainBelow(u.s.head(u.parent), "chalkboard", 0, false)
			return err
		},
		"prune": func(u unreadStore) error {
			r, err := u.s.PruneEmptyChannelDirs(false)
			if err != nil {
				return err
			}
			return skipped(r.Skipped)
		},
		"sweep": func(u unreadStore) error {
			r, err := u.s.SweepUnmarkedNodes(true)
			if err != nil {
				return err
			}
			return skipped(r.Skipped)
		},
		"release": func(u unreadStore) error {
			_, err := u.s.ReleaseQuarantine(u.parent, "ir", 0, t.TempDir(), true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUnreadStore(t)
			before := onDisk(t, u.root)
			err := op(u)
			require.ErrorContains(t, err, ErrUnreadMarker.Error())
			require.ErrorContains(t, err, u.dir)
			require.Equal(t, before, onDisk(t, u.root), "a refused operation wrote")

			u.mend(t)
			if own := refusedForItsOwnReason[name]; own != "" {
				require.ErrorContains(t, op(u), own, "control: the marker can be read")
				return
			}
			require.NoError(t, op(u), "control: the marker can be read")
		})
	}
}

func TestAnUnreadMarkerHoldsNobodyElseUp(t *testing.T) {
	logs := captureLogs(t)
	u := newUnreadStore(t)
	require.False(t, u.s.hasHead(u.child))
	require.Len(t, u.says(t, u.parent), 3)
	_, err := u.s.Append(u.parent, "ir", 0, []byte(`{"more":1}`), nil)
	require.NoError(t, err)
	durableNow(t, u.s)
	fork, err := u.s.ForkTail(u.parent)
	require.NoError(t, err)
	require.Len(t, u.says(t, fork), 4)

	gone, err := u.s.Vanished(u.child)
	require.ErrorIs(t, err, ErrUnreadMarker, "gone: %v", gone)
	require.ErrorIs(t, u.s.Remove(u.parent, true), ErrUnreadMarker)
	require.NoError(t, u.s.Remove(fork, false), "a birth can be taken back: nothing unread hangs on it")
	require.Equal(t, 1, strings.Count(logs.String(), "level=ERROR"), "the log names it once:\n%s", logs.String())
	require.Contains(t, logs.String(), u.dir)

	var heard []string
	u.s.OnMarkerRead(func(trunk TrunkID) { heard = append(heard, trunk) })
	u.mend(t)
	gone, err = u.s.Vanished(u.child)
	require.NoError(t, err)
	require.False(t, gone)
	require.Equal(t, []string{u.child}, heard)
	require.Len(t, u.says(t, u.child), 4, "it reads what it inherits")
	require.ErrorContains(t, u.s.Remove(u.parent, false), "live branch")
	gone, err = u.s.Vanished("nobody")
	require.NoError(t, err)
	require.True(t, gone)
}

// Who is forked from a node whose marker cannot be read does not know what it
// inherits. It waits, with the one file to mend, and goes on without a restart.
func TestWhoIsForkedFromAnUnreadNodeWaits(t *testing.T) {
	logs := captureLogs(t)
	u := newUnreadStore(t)
	waits := func(name string, err error) {
		t.Helper()
		require.ErrorIs(t, err, ErrUnreadMarker, name)
		require.ErrorContains(t, err, u.marker(), name)
	}
	for _, ch := range []string{"ir", "chalkboard"} {
		_, err := u.s.RecordsFrom(u.grand, ch, 0, 0)
		waits(ch, err)
	}
	_, err := u.s.ForkAt(u.grand, 2)
	waits("a fork below what the unread node wrote", err)
	_, err = u.s.Owner(u.grand, 2)
	waits("the owner of an inherited record", err)
	_, err = u.s.Append(u.grand, "ir", 0, []byte(`{"more":1}`), nil)
	waits("a new record", err)
	require.Len(t, u.says(t, u.parent), 3)
	require.Len(t, u.says(t, u.other), 1)
	require.Equal(t, 1, strings.Count(logs.String(), "level=ERROR"), "the log names it once:\n%s", logs.String())

	u.mend(t)
	require.Len(t, u.says(t, u.grand), 5, "it waits on after the mend")
	require.Len(t, u.says(t, u.child), 4)
}

// A cache is no copy that anybody would miss, but one that is opened under the
// wrong parent stays open under it.
func TestACacheBelowAnUnreadNodeWaitsToo(t *testing.T) {
	u := newUnreadStore(t)
	u.s.Trunks.cfg.Derived = func(channel string) bool { return channel == "notes" }
	_, err := u.s.RecordsFrom(u.grand, "notes", 0, 0)
	require.ErrorIs(t, err, ErrUnreadMarker)
	u.mend(t)
	recs, err := u.s.RecordsFrom(u.grand, "notes", 0, 0)
	require.NoError(t, err)
	require.Len(t, recs, 1)
}

// What a node inherits is written down for good when it is cut free of its
// parent. A node that was unread at the start, and asked for by its own fork
// meanwhile, takes all of it along.
func TestANodeThatIsReadLaterTakesAllItInheritsAlong(t *testing.T) {
	u := newUnreadStore(t)
	_, err := u.s.RecordsFrom(u.grand, "ir", 0, 0)
	require.ErrorIs(t, err, ErrUnreadMarker)
	want := []string{}
	u.mend(t)
	require.NoError(t, u.s.EveryMarkerRead())
	require.NoError(t, u.s.Detach(u.s.head(u.child)))
	require.NoError(t, u.s.Remove(u.parent, false))
	require.NoError(t, u.s.Refresh())
	for i := range 3 {
		want = append(want, fmt.Sprintf(`{"%s":%d}`, u.parent, i))
	}
	want = append(want, fmt.Sprintf(`{"%s":0}`, u.child))
	require.Equal(t, want, u.says(t, u.child))
	require.Equal(t, append(want, fmt.Sprintf(`{"%s":0}`, u.grand)), u.says(t, u.grand))
}

func (u unreadStore) stumpFile(name string) string {
	return filepath.Join(u.root, "ir", "s", name)
}

func readForTest(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(body)
}

// The marker of a stump says nothing that cannot be had again. One that was
// read and is not whole is made anew at the start, so nobody waits for it.
func TestTheMarkerOfAStumpIsMadeAnew(t *testing.T) {
	empty := func(path string) error { return os.Truncate(path, 0) }
	for name, harm := range map[string]map[string]func(path string) error{
		"empty":                        {nodeMarkerName: empty},
		"empty, and the fork's marker": {nodeMarkerName: empty, ".fork": empty},
		"empty, without a fork marker": {nodeMarkerName: empty, ".fork": os.Remove},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			whole := map[string]string{}
			u := newUnreadStore(t, func(u unreadStore) {
				u.mend(t)
				for f, do := range harm {
					whole[f] = readForTest(t, u.stumpFile(f))
					require.NoError(t, do(u.stumpFile(f)))
				}
			})
			for f, body := range whole {
				require.Equal(t, body, readForTest(t, u.stumpFile(f)), f)
			}
			require.True(t, u.s.IsStump("s"))
			require.ErrorContains(t, u.s.CreateStump("s"), "already exists")
			require.Len(t, u.says(t, u.grand), 5)
			require.NotContains(t, logs.String(), "level=ERROR")
			require.Equal(t, 1, strings.Count(logs.String(), "level=WARN"), logs.String())
			require.Contains(t, logs.String(), u.stumpFile(nodeMarkerName))
		})
	}
}

// What a stump wrote itself begins at its base.
func TestAStumpWithoutAForkMarkerBeginsWhereItsOwnRecordsDo(t *testing.T) {
	for name, harm := range map[string]func(path string) error{
		"torn": func(path string) error { return os.Truncate(path, 0) },
		"gone": os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			s := bufferedStore(t, root)
			require.NoError(t, s.CreateStump("s"))
			x, err := s.StumpHead("s")
			require.NoError(t, err)
			_, err = x.AppendMain([]byte(`{"born":1}`), nil)
			require.NoError(t, err)
			require.NoError(t, x.SyncCoherent())
			require.NoError(t, x.Close())
			id, err := s.SpawnUnderStump("s")
			require.NoError(t, err)
			require.NoError(t, s.Close())
			fork := filepath.Join(root, "ir", "s", ".fork")
			was := readForTest(t, fork)
			segments, err := filepath.Glob(filepath.Join(root, "ir", "s", "*.jsonl"))
			require.NoError(t, err)
			require.NotEmpty(t, segments, "setup: the stump has no record of its own")
			require.NoError(t, os.Truncate(filepath.Join(root, "ir", "s", nodeMarkerName), 0))
			require.NoError(t, harm(fork))

			s = bufferedStore(t, root)
			defer s.Close()
			require.Equal(t, was, readForTest(t, fork))
			recs, err := s.RecordsFrom(id, "ir", 0, 0)
			require.NoError(t, err)
			require.Equal(t, `{"born":1}`, string(recs[len(recs)-1].Payload))
		})
	}
}

// An error of the reading is no proof that a file is damaged. What the marker
// of a stump says is known without it, and nothing is written.
func TestAStumpWhoseMarkerCannotBeReadIsKnownAllTheSame(t *testing.T) {
	logs := captureLogs(t)
	var closed string
	var before map[string]string
	u := newUnreadStore(t, func(u unreadStore) {
		u.mend(t)
		closed = u.stumpFile(nodeMarkerName)
		require.NoError(t, os.Chmod(closed, 0))
		before = onDisk(t, filepath.Dir(closed))
	})
	t.Cleanup(func() { _ = os.Chmod(closed, 0o644) })
	require.NoError(t, u.s.EveryMarkerRead())
	require.Len(t, u.says(t, u.grand), 5)
	require.ErrorContains(t, u.s.CreateStump("s"), "already exists")
	require.NoError(t, u.s.Refresh())
	require.True(t, u.s.IsStump("s"))
	require.Equal(t, before, onDisk(t, filepath.Dir(closed)), "a file that could not be read was written over")
	require.NotContains(t, logs.String(), "level=ERROR")
	require.Equal(t, 1, strings.Count(logs.String(), "level=WARN"), "the log says it once:\n%s", logs.String())
}

// Where its fork marker cannot be read either, nobody knows what it says.
func TestAStumpWhoseForkMarkerCannotBeReadEitherWaits(t *testing.T) {
	for name, harm := range map[string]func(path string) error{
		"torn":   func(path string) error { return os.Truncate(path, 0) },
		"closed": func(path string) error { return os.Chmod(path, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			var files []string
			var before map[string]string
			u := newUnreadStore(t, func(u unreadStore) {
				u.mend(t)
				files = []string{u.stumpFile(nodeMarkerName), u.stumpFile(".fork")}
				require.NoError(t, harm(files[0]))
				require.NoError(t, os.Chmod(files[1], 0))
				before = onDisk(t, filepath.Dir(files[0]))
			})
			open := func() {
				for _, f := range files {
					_ = os.Chmod(f, 0o644)
				}
			}
			t.Cleanup(open)
			require.ErrorIs(t, u.s.EveryMarkerRead(), ErrUnreadMarker)
			_, err := u.s.RecordsFrom(u.grand, "ir", 0, 0)
			require.ErrorIs(t, err, ErrUnreadMarker)
			require.ErrorContains(t, err, files[1])
			require.Equal(t, before, onDisk(t, filepath.Dir(files[0])), "a file that could not be read was written over")
			open()
			require.Len(t, u.says(t, u.grand), 5, "it is not asked again")
		})
	}
}

func TestOnlyTheWriterOfAStoreMakesAMarkerAnew(t *testing.T) {
	u := newUnreadStore(t, func(u unreadStore) { u.mend(t) })
	require.NoError(t, u.s.Close())
	require.NoError(t, os.Truncate(u.stumpFile(nodeMarkerName), 0))
	reader, err := openTrunks(u.root, testStoreOptions().config())
	require.NoError(t, err)
	defer reader.Close()
	require.True(t, reader.IsStump("s"))
	require.NoError(t, reader.EveryMarkerRead())
	require.Empty(t, readForTest(t, u.stumpFile(nodeMarkerName)))
}

func TestADirectoryWithAnUnreadMarkerCanBeMovedOutOfTheStore(t *testing.T) {
	u := newUnreadStore(t)
	require.ErrorIs(t, u.s.Remove(u.other, false), ErrUnreadMarker)
	require.NoError(t, os.Rename(u.dir, filepath.Join(t.TempDir(), "aside")))
	require.NoError(t, u.s.Remove(u.other, false), "it asks for a restart")
}

// Two nodes that claim one figaro stop a start. A marker that turns out to do
// that when it is read again stays out instead.
func TestAMarkerThatClaimsAnotherFigaroStaysUnread(t *testing.T) {
	u := newUnreadStore(t)
	u.mend(t)
	body, err := os.ReadFile(u.marker())
	require.NoError(t, err)
	claim := strings.Replace(string(body), "trunk="+u.child, "trunk="+u.other, 1)
	require.NoError(t, os.WriteFile(u.marker(), []byte(claim), 0o644))
	require.ErrorContains(t, u.s.Remove(u.parent, true), "already has the head")
	require.Len(t, u.says(t, u.other), 1)
	require.NoError(t, u.s.Refresh(), "a new reading of the tree fails for it")
	require.Len(t, u.says(t, u.other), 1)
}

func TestAMarkerWithoutALineageIsNotRead(t *testing.T) {
	u := newUnreadStore(t, func(u unreadStore) {
		require.NoError(t, os.Chmod(u.marker(), 0o644))
		require.NoError(t, os.Truncate(u.marker(), 0))
	})
	require.ErrorIs(t, u.s.Remove(u.parent, true), ErrUnreadMarker)
}

// A second reading of the tree keeps what the first one knew: of one node when
// its marker cannot be read now, of all when the directory cannot.
func TestALaterReadingKeepsWhatWasKnown(t *testing.T) {
	u := newUnreadStore(t)
	u.mend(t)
	require.NoError(t, u.s.EveryMarkerRead())
	want := u.s.idx.All()

	require.NoError(t, os.Chmod(u.marker(), 0))
	require.NoError(t, u.s.Refresh())
	require.Equal(t, want, u.s.idx.All())
	require.Len(t, u.says(t, u.child), 4)
	require.ErrorIs(t, u.s.Remove(u.parent, true), ErrUnreadMarker, "what it says now is not known")
	u.mend(t)
	require.NoError(t, u.s.EveryMarkerRead())

	main := filepath.Join(u.root, "ir")
	require.NoError(t, os.Chmod(main, 0o300))
	t.Cleanup(func() { _ = os.Chmod(main, 0o755) })
	require.Error(t, u.s.Refresh())
	require.Equal(t, want, u.s.idx.All())
	require.NoError(t, os.Chmod(main, 0o755))
	require.NoError(t, u.s.Refresh())
}

// After a crash a fork marker may be torn; it is written anew from the node's
// own marker. Where that one is read later, so is this.
func TestATornForkMarkerIsMendedWhenItsNodeIsRead(t *testing.T) {
	for name, read := range map[string]func(u unreadStore){
		"by who takes a node":           func(u unreadStore) { require.NoError(t, u.s.EveryMarkerRead()) },
		"at a new reading of the tree":  func(u unreadStore) { require.NoError(t, u.s.Refresh()) },
		"by whoever reads first of all": func(u unreadStore) { require.Len(t, u.says(t, u.other), 1) },
	} {
		t.Run(name, func(t *testing.T) { tornForkMarkerIsMended(t, read) })
	}
}

func tornForkMarkerIsMended(t *testing.T, read func(u unreadStore)) {
	var fork string
	var whole []byte
	u := newUnreadStore(t, func(u unreadStore) {
		fork = filepath.Join(u.dir, ".fork")
		var err error
		whole, err = os.ReadFile(fork)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(fork, nil, 0o644))
		require.NoError(t, MarkUnclean(u.root))
	})
	var heard []string
	u.s.OnMarkerRead(func(trunk TrunkID) { heard = append(heard, trunk) })
	u.mend(t)
	read(u)
	require.Equal(t, []string{u.child}, heard)
	got, err := os.ReadFile(fork)
	require.NoError(t, err)
	require.Equal(t, string(whole), string(got))
	require.Len(t, u.says(t, u.child), 4)
}

// A start after a crash trims what a channel holds beyond the timeline. A
// parent whose only fork is unread looks like one without forks: what the fork
// inherits is never beyond the timeline, so it stays.
func TestTheRepairOfAParentLeavesWhatAnUnreadForkInherits(t *testing.T) {
	var before, after []string
	view := func(u unreadStore) (out []string) {
		x, err := u.s.Head(u.child)
		require.NoError(t, err)
		defer x.Close()
		for _, c := range x.Channels() {
			for lt := uint64(1); lt <= c.Last; lt++ {
				_, body, err := x.Read(c.Name, lt)
				out = append(out, fmt.Sprintf("%s %d %s %v", c.Name, lt, body, err))
			}
		}
		return out
	}
	u := newUnreadStore(t)
	u.mend(t)
	require.NoError(t, u.s.EveryMarkerRead())
	before = view(u)
	_, err := u.s.Append(u.parent, "chalkboard", 40, []byte(`{"ahead":"v"}`), nil)
	require.NoError(t, err)
	require.NoError(t, u.s.Close())
	require.NoError(t, os.Chmod(u.marker(), 0))
	require.NoError(t, MarkUnclean(u.root))

	logs := captureLogs(t)
	opts := testStoreOptions()
	opts.IdleUnload = -1
	u.s, err = OpenStore(u.root, opts)
	require.NoError(t, err)
	defer u.s.Close()
	require.Contains(t, logs.String(), "trimmed incoherent channel tail", "control: the parent was repaired")
	u.mend(t)
	require.NoError(t, u.s.EveryMarkerRead())
	after = view(u)
	require.Equal(t, before, after)
}
