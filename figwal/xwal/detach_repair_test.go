package xwal

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/figwal/log"
	"github.com/jack-work/figaro/figwal/segment"
)

func channelRows(t *testing.T, s *Store, trunk, channel string) []string {
	t.Helper()
	recs, err := s.RecordsFrom(trunk, channel, 0, 0)
	if err != nil {
		t.Fatalf("read %s of %s: %v", channel, trunk, err)
	}
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, fmt.Sprintf("%d:%s", r.ChannelLT, r.Payload))
	}
	return out
}

type trunkRows struct{ main, state []string }

func readRows(t *testing.T, s *Store, trunk string) trunkRows {
	t.Helper()
	return trunkRows{channelRows(t, s, trunk, "main"), channelRows(t, s, trunk, "state")}
}

func appendTurns(t *testing.T, s *Store, trunk, tag string, n int) {
	t.Helper()
	for i := range n {
		lt, err := s.Append(trunk, "main", 0, fmt.Appendf(nil, `{"%s":%d}`, tag, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(trunk, "state", lt, fmt.Appendf(nil, `{"%s":%d}`, tag, i), nil); err != nil {
			t.Fatal(err)
		}
	}
}

func snapshotFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func putFile(t *testing.T, root, rel string, body []byte, present bool) {
	t.Helper()
	p := filepath.Join(root, rel)
	if !present {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func reopen(t *testing.T, s *Store, dir string) *Store {
	t.Helper()
	if s != nil {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	s, err := OpenStore(dir, rootDetachOptions())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// detachFixture is a child node forked from a parent with records, and the
// files a completed Detach of the child changes, before and after. Without
// records of its own, the child's absorbed 0001 is its log's tail and takes
// its appends.
type detachFixture struct {
	dir, child, node string
	pre, post        map[string][]byte
	changed          []string
}

func newDetachFixture(t *testing.T, ownRecords bool) *detachFixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "s")
	s := reopen(t, nil, dir)
	parent, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	appendTurns(t, s, parent, "p", 3)
	durableNow(t, s)
	child, err := s.Fork(parent, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ownRecords {
		appendTurns(t, s, child, "c", 3)
	}
	node, ok := s.HeadNode(child)
	if !ok {
		t.Fatalf("no head node for %s", child)
	}
	s = reopen(t, s, dir)
	pre := snapshotFiles(t, dir)
	if err := s.Detach(node); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	post := snapshotFiles(t, dir)
	n := fsName(node)
	changed := []string{
		filepath.Join("main", n, segFileName(1, jsonl)),
		filepath.Join("state", n, segFileName(1, jsonl)),
		filepath.Join("main", n, ".fork"),
		filepath.Join("state", n, ".fork"),
		filepath.Join("main", n, nodeMarkerName),
	}
	for rel, b := range post {
		if !strings.Contains(rel, string(filepath.Separator)+n+string(filepath.Separator)) {
			continue
		}
		if old, ok := pre[rel]; ok && bytes.Equal(old, b) {
			continue
		}
		known := false
		for _, c := range changed {
			known = known || c == rel
		}
		if !known {
			t.Fatalf("detach changed %s, which the crash images below do not cover", rel)
		}
	}
	return &detachFixture{dir: dir, child: child, node: node, pre: pre, post: post, changed: changed}
}

// crashAfter puts the store in the image a kill leaves after the first k of
// Detach's writes landed, in the order Detach makes them.
func (f *detachFixture) crashAfter(t *testing.T, k int) {
	t.Helper()
	for i, rel := range f.changed {
		img := f.pre
		if i < k {
			img = f.post
		}
		b, ok := img[rel]
		putFile(t, f.dir, rel, b, ok)
	}
}

var jsonl = func() segment.SegmentCodec {
	c, err := codecByName("jsonl")
	if err != nil {
		panic(err)
	}
	return c
}()

// A Detach killed between any two of its writes, then the store reopened
// and written to, then Detach run again: every record the child held, and
// every record written in between, is still there, and the second Detach
// completes the first.
func TestDetachInterruptedAtEachStepLosesNoRecord(t *testing.T) {
	steps := []string{
		"before any write, a half-built scratch segment left",
		"main absorbed",
		"main and state absorbed",
		"main flipped to base=1",
		"both flipped, .node not yet rewritten",
	}
	for _, own := range []bool{false, true} {
		for k, name := range steps {
			t.Run(fmt.Sprintf("own records=%v/%s", own, name), func(t *testing.T) {
				detachInterruptedAt(t, own, k)
			})
		}
	}
}

func detachInterruptedAt(t *testing.T, own bool, k int) {
	f := newDetachFixture(t, own)
	f.crashAfter(t, k)
	if k == 0 {
		half := f.post[f.changed[0]]
		putFile(t, f.dir, filepath.Join("main", fsName(f.node), ".absorb-1"), half[:len(half)/2], true)
	}
	s := reopen(t, nil, f.dir)
	want := readRows(t, s, f.child)
	held := 4
	if own {
		held += 3
	}
	if len(want.main) != held || len(want.state) != held {
		t.Fatalf("after the crash the child reads %v, want %d records on each channel", want, held)
	}
	appendTurns(t, s, f.child, "after", 4)
	s = reopen(t, s, f.dir)
	got := readRows(t, s, f.child)
	if len(got.main) != held+4 || len(got.state) != held+4 ||
		fmt.Sprint(got.main[:held], got.state[:held]) != fmt.Sprint(want.main, want.state) {
		t.Fatalf("after appends the child reads %v, want %v and 4 more on each channel", got, want)
	}
	want = got
	if err := s.Detach(f.node); err != nil {
		t.Fatalf("detach re-run: %v", err)
	}
	live := s.idx.All()
	if err := s.Refresh(); err != nil {
		t.Fatal(err)
	}
	if rescan := s.idx.All(); !maps.EqualFunc(live, rescan, func(a, b *NodeInfo) bool { return *a == *b }) {
		t.Fatalf("after the re-run the index is\n%v\nand a rescan of the markers\n%v", live, rescan)
	}
	if got := readRows(t, s, f.child); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("after the re-run the child reads\n%v\nwant\n%v", got, want)
	}
	s = reopen(t, s, f.dir)
	defer s.Close()
	if got := readRows(t, s, f.child); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("after the re-run and a reopen the child reads\n%v\nwant\n%v", got, want)
	}
	for _, ch := range []string{"main", "state"} {
		if b, _ := os.ReadFile(filepath.Join(f.dir, ch, fsName(f.node), ".fork")); string(b) != "base=1\n" {
			t.Errorf("%s .fork is %q after the re-run, want base=1", ch, b)
		}
	}
	if m, _, _ := readNodeMarker(filepath.Join(f.dir, "main", fsName(f.node))); m.from != "" {
		t.Errorf("the re-run left .node from=%q, want the node detached", m.from)
	}
}

// The repair is a .fork write and nothing else: a kill inside it leaves
// either the interrupted image with scratch files beside it, or the
// finished one. Both open with every record.
func TestTheRepairSurvivesAKillInsideIt(t *testing.T) {
	for _, flipped := range []bool{false, true} {
		t.Run(fmt.Sprintf("fork-written=%v", flipped), func(t *testing.T) {
			f := newDetachFixture(t, false)
			f.crashAfter(t, 2)
			s := reopen(t, nil, f.dir)
			want := readRows(t, s, f.child)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			f.crashAfter(t, 2)
			n := fsName(f.node)
			half := f.post[f.changed[1]]
			putFile(t, f.dir, filepath.Join("state", n, ".absorb-1"), half[:len(half)/2], true)
			putFile(t, f.dir, filepath.Join("state", n, "..fork-123"), []byte("base=1\n"), true)
			if flipped {
				putFile(t, f.dir, filepath.Join("state", n, ".fork"), []byte("base=1\n"), true)
			}
			s = reopen(t, nil, f.dir)
			appendTurns(t, s, f.child, "after", 2)
			s = reopen(t, s, f.dir)
			defer s.Close()
			got := readRows(t, s, f.child)
			if len(got.state) != len(want.state)+2 || fmt.Sprint(got.state[:len(want.state)]) != fmt.Sprint(want.state) {
				t.Fatalf("after a kill inside the repair the child reads state\n%v\nwant\n%v and two more", got.state, want.state)
			}
			if b, _ := os.ReadFile(filepath.Join(f.dir, "state", n, ".fork")); string(b) != "base=1\n" {
				t.Errorf("state .fork is %q after the reopen, want the absorb finished at base=1", b)
			}
		})
	}
}

// If the segment below the base is not what absorbing the parent's prefix
// would build, it is not this interrupted Detach, and the open refuses
// without rewriting anything.
func TestOpenRefusesASegmentBelowTheBaseThatIsNotTheParentsPrefix(t *testing.T) {
	f := newDetachFixture(t, false)
	f.crashAfter(t, 2)
	n := fsName(f.node)
	rewriteSegment(t, filepath.Join(f.dir, "state", n), 1, 2, []byte(`{"m":2,"p":{"foreign":true},"t":1}`))
	before := snapshotFiles(t, filepath.Join(f.dir, "state", n))

	s := reopen(t, nil, f.dir)
	defer s.Close()
	_, err := s.RecordsFrom(f.child, "state", 0, 0)
	if !errors.Is(err, ErrAbsorbConflict) {
		t.Fatalf("reading a channel with a foreign segment below its base: %v, want ErrAbsorbConflict", err)
	}
	base := strings.TrimSpace(strings.TrimPrefix(string(f.pre[filepath.Join("state", n, ".fork")]), "base="))
	for _, part := range []string{filepath.Join("state", n), "base " + base, segFileName(1, jsonl)} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the refusal %q does not name %q", err, part)
		}
	}
	lt, err := s.Append(f.child, "main", 0, []byte(`{"x":1}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(f.child, "state", lt, []byte(`{"x":1}`), nil); !errors.Is(err, ErrAbsorbConflict) {
		t.Errorf("append to the refused channel: %v, want ErrAbsorbConflict", err)
	}
	if err := s.Detach(f.node); !errors.Is(err, ErrAbsorbConflict) {
		t.Errorf("detach of the refused node: %v, want ErrAbsorbConflict", err)
	}
	after := snapshotFiles(t, filepath.Join(f.dir, "state", n))
	for rel, b := range before {
		if !bytes.Equal(after[rel], b) {
			t.Errorf("the refusal rewrote state/%s/%s", n, rel)
		}
	}
}

// absorbPrefix publishes without replacing: a segment already at its name
// stands if it is this very prefix and refuses otherwise.
func TestAbsorbNeverReplacesASegment(t *testing.T) {
	f := newDetachFixture(t, true)
	f.crashAfter(t, 0)
	n := fsName(f.node)
	absorbed := f.post[filepath.Join("state", n, segFileName(1, jsonl))]
	for _, tc := range []struct {
		name  string
		body  []byte
		valid bool
	}{
		{"the same prefix", absorbed, true},
		{"other records", append(append([]byte(nil), absorbed...), absorbed[bytes.IndexByte(absorbed, '\n')+1:]...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := reopen(t, nil, f.dir)
			defer s.Close()
			x, err := s.Head(f.child)
			if err != nil {
				t.Fatal(err)
			}
			defer x.Close()
			ch := x.channel("state")
			l, err := ch.Log()
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(f.dir, "state", n)
			seg := filepath.Join(dir, segFileName(1, jsonl))
			putFile(t, f.dir, filepath.Join("state", n, segFileName(1, jsonl)), tc.body, true)
			defer os.Remove(seg)
			err = absorbPrefix(dir, l, l.ForkBase(), ch.absorbInitial(), x.codec)
			if tc.valid && err != nil {
				t.Fatalf("absorb over the identical prefix: %v", err)
			}
			if !tc.valid && !errors.Is(err, ErrAbsorbConflict) {
				t.Fatalf("absorb over other records: %v, want ErrAbsorbConflict", err)
			}
			if b, _ := os.ReadFile(seg); !bytes.Equal(b, tc.body) {
				t.Errorf("absorb rewrote %s", seg)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, ".absorb-*")); len(left) > 0 {
				t.Errorf("absorb left its scratch segment behind: %v", left)
			}
		})
	}
}

// Export absorbs the top node's prefix into scratch and adds the node's own
// files; in the interrupted layout both held a 0001. Open now finishes or
// refuses that layout first, and the package never names a file twice.
func TestExportOfAnInterruptedDetach(t *testing.T) {
	t.Run("finished on open", func(t *testing.T) {
		dir, tr := interruptedRootTrunk(t)
		s := reopen(t, nil, dir)
		defer s.Close()
		e, err := s.Export(tr, "0123abcd")
		if err != nil {
			t.Fatalf("export: %v", err)
		}
		defer e.Close()
		seen := map[string]int{}
		for _, f := range e.Files {
			seen[f.Node+"/"+f.Channel+"/"+f.Name]++
		}
		for k, c := range seen {
			if c > 1 {
				t.Errorf("the package holds %s %d times", k, c)
			}
		}
	})
	t.Run("refused", func(t *testing.T) {
		dir, tr := interruptedRootTrunk(t)
		s := reopen(t, nil, dir)
		node, _ := s.HeadNode(tr)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		rewriteSegment(t, filepath.Join(dir, "state", fsName(node)), 1, 1, []byte(`{"m":1,"p":{"foreign":true},"t":1}`))
		s = reopen(t, nil, dir)
		defer s.Close()
		if _, err := s.Export(tr, "0123abcd"); !errors.Is(err, ErrAbsorbConflict) {
			t.Fatalf("export of a foreign segment below the base: %v, want ErrAbsorbConflict", err)
		}
	})
	t.Run("a killed write's temps stay out", func(t *testing.T) {
		dir, tr := interruptedRootTrunk(t)
		s := reopen(t, nil, dir)
		node, _ := s.HeadNode(tr)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		for _, ch := range []string{"main", "state"} {
			putFile(t, dir, filepath.Join(ch, fsName(node), ".absorb-4242"), []byte("half"), true)
			putFile(t, dir, filepath.Join(ch, fsName(node), "..fork-777"), []byte("base=1\n"), true)
		}
		s = reopen(t, nil, dir)
		defer s.Close()
		e, err := s.Export(tr, "0123abcd")
		if err != nil {
			t.Fatalf("export: %v", err)
		}
		defer e.Close()
		for _, f := range e.Files {
			if strings.HasPrefix(f.Name, ".absorb-") || strings.HasPrefix(f.Name, "..fork-") {
				t.Errorf("the package carries %s/%s/%s", f.Node, f.Channel, f.Name)
			}
		}
	})
	t.Run("a name added twice", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, segFileName(1, jsonl)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		e := &Export{}
		keep := func(string) bool { return true }
		if err := e.addDir("n0", "state", dir, keep); err != nil {
			t.Fatal(err)
		}
		if err := e.addDir("n0", "state", dir, keep); !errors.Is(err, ErrAbsorbConflict) {
			t.Fatalf("adding %s twice: %v, want ErrAbsorbConflict", segFileName(1, jsonl), err)
		}
	})
}

// interruptedRootTrunk is the layout TestCrashKill found: a root-level
// trunk whose state prefix was absorbed into its own 0001 under base=2,
// with records appended after it.
func interruptedRootTrunk(t *testing.T) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "s")
	s := reopen(t, nil, dir)
	tr, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	node, _ := s.HeadNode(tr)
	if err := s.Detach(node); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	putFile(t, dir, filepath.Join("state", fsName(node), ".fork"), []byte("base=2\n"), true)
	b, err := os.ReadFile(filepath.Join(dir, "state", fsName(node), segFileName(1, jsonl)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"_idx":1,`)) {
		t.Fatalf("the absorbed state segment holds no record 1: %s", b)
	}
	return dir, tr
}

// Why TestCrashKill's n0 says .node from= and .fork base=2 at once: from=
// names the store root, whose channel directories hold record 1 (main's
// genesis, state's initial watermark). Every root-level trunk forks it at
// 2, so its first Detach absorbs record 1 into its own 0001.
func TestARootLevelNodeForksTheStoreRootAtTwo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s")
	s := reopen(t, nil, dir)
	defer s.Close()
	tr, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	node, _ := s.HeadNode(tr)
	m, ok, _ := readNodeMarker(filepath.Join(dir, "main", fsName(node)))
	if !ok || m.from != "" {
		t.Fatalf("root-level node marker %+v, want from= empty", m)
	}
	for _, ch := range []string{"main", "state"} {
		if b, _ := os.ReadFile(filepath.Join(dir, ch, fsName(node), ".fork")); string(b) != "base=2\n" {
			t.Errorf("%s .fork %q, want base=2", ch, b)
		}
		root, err := os.ReadFile(filepath.Join(dir, ch, segFileName(1, jsonl)))
		if err != nil || !bytes.Contains(root, []byte(`"_idx":1,`)) {
			t.Errorf("the store root's %s 0001 holds no record 1: %q %v", ch, root, err)
		}
		if _, err := os.Stat(filepath.Join(dir, ch, fsName(node), segFileName(1, jsonl))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a fresh root-level node already owns %s 0001: %v", ch, err)
		}
	}
	if rows := channelRows(t, s, tr, "state"); len(rows) != 1 || !strings.HasPrefix(rows[0], "1:") {
		t.Errorf("a fresh root-level trunk reads state %v, want the root's record 1", rows)
	}
}

// rewriteSegment replaces record idx of the headered segment at base in dir
// with payload, keeping every frame valid.
func rewriteSegment(t *testing.T, dir string, base, idx uint64, payload []byte) {
	t.Helper()
	path := filepath.Join(dir, segFileName(base, jsonl))
	src, err := segment.OpenReadOnlyHeadered(path, jsonl, base)
	if err != nil {
		t.Fatal(err)
	}
	tmp := path + ".rewrite"
	dst, err := segment.Create(tmp, jsonl, base, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := dst.WriteHeader(src.Header()); err != nil {
		t.Fatal(err)
	}
	for i := base; i <= src.LastIndex(); i++ {
		p, err := src.ReadIndex(i - base)
		if err != nil {
			t.Fatal(err)
		}
		if i == idx {
			p = payload
		}
		if _, err := dst.Append(p); err != nil {
			t.Fatal(err)
		}
	}
	if src.LastIndex() < idx {
		t.Fatalf("segment %s ends at %d, before %d", path, src.LastIndex(), idx)
	}
	src.Close()
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// Handles that open a channel in the interrupted layout while a Detach of
// the same node runs each judge or build the absorbed prefix at once. Each
// must work from its own scratch, under one lock per dir: a shared scratch
// let one builder link another's half-written file as the final segment.
// The handles here are private logs, so every one of them repairs.
func TestConcurrentRepairsAndDetachOfOneNodeLoseNothing(t *testing.T) {
	image, parentNode, node := interruptedImageWithAppends(t)
	n := fsName(node)
	segs := map[string][]byte{}
	for _, ch := range []string{"main", "state"} {
		b, err := os.ReadFile(filepath.Join(image, ch, n, segFileName(1, jsonl)))
		if err != nil {
			t.Fatal(err)
		}
		segs[ch] = b
	}
	// The payload cache keeps one node per segment path, and Drop on one
	// Segment races At on another instance of the same path: a separate
	// finding. Private logs beside the hot store make exactly that pair.
	old := segment.CacheBudget()
	segment.SetCacheBudget(0)
	defer segment.SetCacheBudget(old)
	cfg := rootDetachOptions().config()
	iterations := 40
	if testing.Short() {
		iterations = 8
	}
	for it := range iterations {
		dir := filepath.Join(t.TempDir(), "s")
		if err := os.CopyFS(dir, os.DirFS(image)); err != nil {
			t.Fatal(err)
		}
		d, err := openTrunks(dir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		rx, err := Open(dir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		state := rx.channel("state")
		opts, initial, codec := rx.channelOpts(state), state.absorbInitial(), rx.codec
		if err := rx.Close(); err != nil {
			t.Fatal(err)
		}
		const readers = 4
		var logs []*log.Log
		for range readers {
			p, err := log.Open(filepath.Join(dir, "state", fsName(parentNode)), opts)
			if err != nil {
				t.Fatal(err)
			}
			o := opts
			o.Parent = p.Disk()
			l, err := log.Open(filepath.Join(dir, "state", n), o)
			if err != nil {
				t.Fatal(err)
			}
			if segs := l.SegmentBaseIndexes(); len(segs) == 0 || segs[0] >= l.ForkBase() {
				t.Fatalf("a handle opened %v under base %d, want the interrupted layout", segs, l.ForkBase())
			}
			logs = append(logs, l, p)
		}
		start := make(chan struct{})
		errs := make(chan error, readers+1)
		rows := make(chan []string, readers)
		go func() {
			<-start
			errs <- d.Detach(node)
		}()
		for i := 0; i < len(logs); i += 2 {
			l := logs[i]
			go func() {
				<-start
				err := finishInterruptedAbsorb(filepath.Join(dir, "state", n), l, initial, codec)
				var got []string
				if err == nil {
					err = l.Range(1, func(idx uint64, payload []byte) error {
						got = append(got, fmt.Sprintf("%d:%s", idx, payload))
						return nil
					})
				}
				errs <- err
				rows <- got
			}()
		}
		close(start)
		for range readers + 1 {
			if err := <-errs; err != nil {
				t.Fatalf("iteration %d: %v", it, err)
			}
		}
		var want []string
		for range readers {
			got := <-rows
			if want == nil {
				want = got
			}
			if len(got) != 7 || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("iteration %d: a handle read %d state records, %v; want the 4 inherited and 3 appended", it, len(got), got)
			}
		}
		for _, l := range logs {
			l.Close()
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		for ch, b := range segs {
			got, err := os.ReadFile(filepath.Join(dir, ch, n, segFileName(1, jsonl)))
			if err != nil || !bytes.Equal(got, b) {
				t.Fatalf("iteration %d: %s 0001 is %d bytes (%v), want the parent's prefix plus the appends, %d bytes", it, ch, len(got), err, len(b))
			}
			if fk, _ := os.ReadFile(filepath.Join(dir, ch, n, ".fork")); string(fk) != "base=1\n" {
				t.Fatalf("iteration %d: %s .fork is %q, want base=1", it, ch, fk)
			}
		}
		if left, _ := filepath.Glob(filepath.Join(dir, "*", n, ".absorb-*")); len(left) > 0 {
			t.Fatalf("iteration %d: scratch left behind: %v", it, left)
		}
	}
}

// interruptedImageWithAppends is a store where a child's Detach absorbed
// both channels and was killed before any .fork write, and three turns were
// then appended into the absorbed 0001s.
func interruptedImageWithAppends(t *testing.T) (dir, parentNode, node string) {
	t.Helper()
	f := newDetachFixture(t, false)
	s := reopen(t, nil, f.dir)
	appendTurns(t, s, f.child, "after", 3)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, rel := range f.changed[2:] {
		putFile(t, f.dir, rel, f.pre[rel], true)
	}
	for _, p := range []string{".lock", ".unclean"} {
		os.Remove(filepath.Join(f.dir, p))
	}
	m, ok, _ := readNodeMarker(filepath.Join(f.dir, "main", fsName(f.node)))
	if !ok || m.from == "" {
		t.Fatalf("the interrupted child's .node %+v names no parent", m)
	}
	return f.dir, m.from, f.node
}
