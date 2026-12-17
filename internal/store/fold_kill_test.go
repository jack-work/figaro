//go:build !windows

package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/arialog"
)

// A fold runs on the migration's copy. A kill anywhere in it leaves the live
// store as it was; the copy is thrown away and the next start folds a fresh
// one whole. A fold reopened in place after a kill folds whole too, and may
// leave a write's *.tmp behind, which no reader of the index opens. Either way
// the store, row by row, is the one an unkilled fold makes.
var foldKillPoints = []struct {
	point string
	nth   int
}{
	{"materialize", 1}, {"materialize", 6}, {"materialize", 12},
	{"row", 1}, {"row", 5}, {"row", 9},
	{"husk", 1},
	{"cursors", 1}, {"cursors", 3},
	{"collected", 1}, {"collected", 3},
	{"reconciled", 1},
	{"retained", 1}, {"retained", 6}, {"retained", 12},
	{"recorded", 1},
}

func TestFoldKillChild(t *testing.T) {
	dir := os.Getenv("FOLD_KILL_STORE")
	if dir == "" {
		t.Skip("child half of TestAKilledFoldLeavesTheStoreAnUnkilledFoldMakes")
	}
	point := os.Getenv("FOLD_KILL_AT")
	at, _ := strconv.Atoi(os.Getenv("FOLD_KILL_NTH"))
	var seen atomic.Int64
	b, err := runOpenStepsWatched(dir, legacySegment, os.Getenv("FOLD_KILL_LIVE"), func(p string) {
		if name, _, _ := strings.Cut(p, ":"); name == point {
			if seen.Add(1) == int64(at) {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	os.Exit(3)
}

func killFoldAt(t *testing.T, dir, live, point string, nth int) bool {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", "^TestFoldKillChild$")
	cmd.Env = append(os.Environ(), "FOLD_KILL_STORE="+dir, "FOLD_KILL_LIVE="+live, "FOLD_KILL_AT="+point, "FOLD_KILL_NTH="+strconv.Itoa(nth))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the fold child at %s #%d: %v\n%s", point, nth, err, out)
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL {
		return true
	}
	if exit.ExitCode() == 3 {
		return false
	}
	t.Fatalf("the fold child at %s #%d failed: %v\n%s", point, nth, err, out)
	return false
}

func TestAKilledFoldLeavesTheStoreAnUnkilledFoldMakes(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the test binary")
	}
	live := filepath.Join(t.TempDir(), "arias")
	buildWideLegacyStore(t, live, 11)
	before := treeBytes(t, live)
	whole := filepath.Join(t.TempDir(), "next")
	copyTree(t, live, whole)
	foldCopy(t, whole, live)
	want := foldedDump(t, whole)
	if !strings.Contains(want, "\nrow ") {
		t.Fatal("the unkilled fold wrote no study rows: the fixture does not reach materialize")
	}
	for _, k := range foldKillPoints {
		t.Run(fmt.Sprintf("%s/%d", k.point, k.nth), func(t *testing.T) {
			next := filepath.Join(t.TempDir(), "next")
			copyTree(t, live, next)
			if !killFoldAt(t, next, live, k.point, k.nth) {
				t.Fatalf("the fold does not reach %s %d times: the table is stale", k.point, k.nth)
			}
			if diff := treeDiff(before, treeBytes(t, live)); diff != "" {
				t.Fatalf("a fold killed at %s #%d touched the live store:\n%s", k.point, k.nth, diff)
			}
			if err := os.RemoveAll(next); err != nil {
				t.Fatal(err)
			}
			copyTree(t, live, next)
			foldCopy(t, next, live)
			if got := foldedDump(t, next); got != want {
				t.Fatalf("the fold after a kill at %s #%d differs from an unkilled fold:\n%s", k.point, k.nth, dumpDiff(want, got))
			}

			inPlace := filepath.Join(t.TempDir(), "in-place")
			copyTree(t, live, inPlace)
			if !killFoldAt(t, inPlace, live, k.point, k.nth) {
				t.Fatalf("the in-place fold does not reach %s %d times", k.point, k.nth)
			}
			foldCopy(t, inPlace, live)
			if got := foldedDump(t, inPlace); got != want {
				t.Fatalf("a fold reopened in place after a kill at %s #%d differs from an unkilled fold:\n%s", k.point, k.nth, dumpDiff(want, got))
			}
		})
	}
}

func foldCopy(t *testing.T, dir, live string) {
	t.Helper()
	b, err := runOpenSteps(dir, legacySegment, live)
	if err != nil {
		t.Fatalf("fold %s: %v", dir, err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

func buildWideLegacyStore(t *testing.T, dir string, n int) {
	t.Helper()
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	arias := newWatchers(t, b, n)
	var live []string
	for i := 0; i < 3; i++ {
		src, _, err := b.CreateForm("", setPatch(map[string]string{"brief": fmt.Sprintf("live %d", i)}))
		if err != nil {
			t.Fatal(err)
		}
		live = append(live, src)
	}
	dead, _, err := b.CreateForm("", setPatch(map[string]string{"brief": "dead"}))
	if err != nil {
		t.Fatal(err)
	}
	sources := append(append([]string(nil), live...), dead)
	for i, w := range arias {
		if i%3 == 0 {
			if _, err := b.StudyForm(w, live[0], nil); err != nil {
				t.Fatal(err)
			}
		}
		if i%4 == 1 {
			if _, err := b.StudyForm(w, live[1], nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	user, _ := json.Marshal(message.Message{Role: message.RoleInput})
	for round := 0; round < 4; round++ {
		vs := map[string]uint64{}
		for _, src := range sources {
			if round == 0 {
				writeLegacyLibretto(t, b, src)
			} else {
				writeLegacyLibrettoTail(t, b, src, 12)
			}
			v, _ := librettoState(t, b, src)
			vs[src] = v
		}
		for i, w := range arias {
			cursors := map[string]uint64{}
			for j, src := range sources {
				if (i+j+round)%3 != 0 || j == i%4 {
					cursors[legacyCursorPrefix+src] = vs[src]
				}
			}
			stampLegacy(t, b, w, cursors)
			if i%2 == 0 {
				if _, _, _, err := b.store.trunks.AppendCursors(w, user, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		if round == 1 {
			x, err := b.store.openNode(arias[0])
			if err != nil {
				t.Fatal(err)
			}
			_, last, _ := x.ChannelBounds(chanIR)
			x.Close()
			_, alt, err := b.ForkAt(arias[0], last-1)
			if err != nil {
				t.Fatal(err)
			}
			arias = append(arias, alt)
		}
	}
	if err := b.Remove(dead, false); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.LibrettosOut = false
	f.StoreVersion = foldedGeneration - 1
	if err := writeSchema(dir, f); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

func foldedDump(t *testing.T, dir string) string {
	t.Helper()
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	defer b.Close()
	var ids []string
	for _, n := range b.store.Conversations() {
		ids = append(ids, n.ID)
	}
	sort.Strings(ids)
	var out []string
	for _, id := range ids {
		rows, err := b.OpenStudyDeltas(id)
		if err != nil {
			t.Fatalf("rows of %s: %v", id, err)
		}
		for _, e := range rows.Read() {
			p, _ := json.Marshal(e.Payload)
			out = append(out, fmt.Sprintf("row %s lt=%d %s", id, e.FigaroLT, p))
		}
		ir, err := b.OpenFigIR(id)
		if err != nil {
			t.Fatalf("IR of %s: %v", id, err)
		}
		for _, e := range ir.Read() {
			sv, _ := json.Marshal(e.StudyVersions)
			sg, _ := json.Marshal(e.StudyGone)
			out = append(out, fmt.Sprintf("ir %s lt=%d sv=%s gone=%s", id, e.LT, sv, sg))
		}
	}
	for _, source := range b.indexedSources() {
		ix, err := b.StudyIndexOf(source)
		p, _ := json.Marshal(ix.Studiers)
		out = append(out, fmt.Sprintf("studiers %s %s %v", source, p, err))
	}
	for _, root := range []string{studyIndexRoot(dir), filepath.Join(dir, "_librettos")} {
		for rel, body := range treeBytes(t, root) {
			if strings.HasSuffix(rel, ".tmp") || (root == studyIndexRoot(dir) && !strings.Contains(rel, "/")) {
				continue
			}
			out = append(out, fmt.Sprintf("file %s %s", rel, body))
		}
	}
	var stumps []string
	for _, st := range b.store.trunks.Stumps() {
		stumps = append(stumps, st.Name)
	}
	sort.Strings(stumps)
	out = append(out, "stumps "+strings.Join(stumps, ","))
	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	fs, _ := json.Marshal(f)
	out = append(out, "schema "+string(fs))
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func treeBytes(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = string(body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func treeDiff(want, got map[string]string) string {
	var d []string
	for k, v := range want {
		if g, ok := got[k]; !ok {
			d = append(d, "- "+k)
		} else if !bytes.Equal([]byte(g), []byte(v)) {
			d = append(d, "~ "+k)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			d = append(d, "+ "+k)
		}
	}
	sort.Strings(d)
	return strings.Join(d, "\n")
}

func dumpDiff(want, got string) string {
	w, g := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(want, "\n") {
		w[l] = true
	}
	for _, l := range strings.Split(got, "\n") {
		g[l] = true
	}
	var d []string
	for l := range w {
		if !g[l] {
			d = append(d, "- "+l)
		}
	}
	for l := range g {
		if !w[l] {
			d = append(d, "+ "+l)
		}
	}
	sort.Strings(d)
	if len(d) > 12 {
		d = append(d[:12], fmt.Sprintf("... %d more", len(d)-12))
	}
	return strings.Join(d, "\n")
}

// The study rows channel takes a row only past its tail, in a batch as one by
// one: a fold that wrote a record's row again would be refused, not doubled.
func TestABatchOfStudyRowsAtOrBeforeTheTailIsRefused(t *testing.T) {
	b := NewTestBackend(t)
	aria := newWatchers(t, b, 1)[0]
	if err := b.PutStudyRow(aria, 2, json.RawMessage(`["seed"]`)); err != nil {
		t.Fatal(err)
	}
	log, err := b.OpenStudyDeltas(aria)
	if err != nil {
		t.Fatal(err)
	}
	row := func(lt uint64) arialog.Entry[[]json.RawMessage] {
		return arialog.Entry[[]json.RawMessage]{FigaroLT: lt, Payload: []json.RawMessage{json.RawMessage(`"r"`)}}
	}
	for _, rows := range [][]arialog.Entry[[]json.RawMessage]{
		{row(2), row(3)},
		{row(3), row(3)},
		{row(1)},
	} {
		if _, err := arialog.AppendBatch(log, rows); !errors.Is(err, xwal.ErrNotNew) {
			t.Fatalf("batch %v: err = %v, want refused as not new", rows, err)
		}
		if n := len(log.Read()); n != 1 {
			t.Fatalf("a refused batch left %d rows, want the seed alone", n)
		}
	}
}
