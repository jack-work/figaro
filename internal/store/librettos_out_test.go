//go:build !windows

package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

type legacyStamp struct {
	version uint64
	state   string
}

type legacyFixture struct {
	dir     string
	aria    string
	live    []string
	dead    string
	stamped map[string][]legacyStamp
}

func writeLegacyLibretto(t *testing.T, b *XwalBackend, source string) {
	t.Helper()
	stump := legacyLibrettoPrefix + trimSigil(source)
	if err := b.store.ensureStump(stump); err != nil {
		t.Fatal(err)
	}
	lib, err := OpenForm(&stumpFormLog{store: b.store, stump: stump})
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	src, err := b.form(source)
	if err != nil {
		t.Fatal(err)
	}
	snap, head := src.Snapshot()
	seed := map[string]json.RawMessage{form.KeyLibrettoAlive: json.RawMessage("true"), legacyLibrettoRefsKey: json.RawMessage("[]")}
	for k, v := range snap.All() {
		if !form.HarnessKey(k) {
			seed[k] = v
		}
	}
	seed[legacyLibrettoAtKey] = json.RawMessage(strconv.FormatUint(head, 10))
	if _, _, err := lib.ApplyEffectPrivileged(form.Build(form.Snapshot{}, seed, nil), 0); err != nil {
		t.Fatal(err)
	}
}

func userKeys(s form.Snapshot) string {
	out := map[string]json.RawMessage{}
	for k, v := range s.All() {
		if !form.HarnessKey(k) && k != legacyLibrettoAtKey && k != legacyLibrettoRefsKey && k != form.KeyLibrettoAlive {
			out[k] = v
		}
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}

func librettoState(t *testing.T, b *XwalBackend, source string) (uint64, string) {
	t.Helper()
	f, err := OpenForm(&stumpFormLog{store: b.store, stump: legacyLibrettoPrefix + trimSigil(source)})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	snap, v := f.Snapshot()
	return v, userKeys(snap)
}

func trimSigil(id string) string {
	if len(id) > 0 && id[0] == '@' {
		return id[1:]
	}
	return id
}

func stampLegacy(t *testing.T, b *XwalBackend, aria string, cursors map[string]uint64) {
	t.Helper()
	payload, _ := json.Marshal(message.Message{Role: message.RoleOutput})
	if _, _, _, err := b.store.trunks.AppendCursors(aria, payload, nil, cursors); err != nil {
		t.Fatal(err)
	}
}

func buildLegacyStore(t *testing.T, dir string, also ...func(*XwalBackend, legacyFixture)) legacyFixture {
	t.Helper()
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	fx := legacyFixture{dir: dir, stamped: map[string][]legacyStamp{}}
	fx.aria = newWatchers(t, b, 1)[0]
	for i := 0; i < 3; i++ {
		src, _, err := b.CreateForm("", setPatch(map[string]string{"brief": fmt.Sprintf("live %d", i)}))
		if err != nil {
			t.Fatal(err)
		}
		fx.live = append(fx.live, src)
	}
	dead, _, err := b.CreateForm("", setPatch(map[string]string{"brief": "dead"}))
	if err != nil {
		t.Fatal(err)
	}
	fx.dead = dead
	for round := 0; round < 4; round++ {
		cursors := map[string]uint64{}
		for _, src := range append(append([]string(nil), fx.live...), dead) {
			if round == 0 {
				writeLegacyLibretto(t, b, src)
			} else {
				writeLegacyLibrettoTail(t, b, src, 40)
			}
			v, state := librettoState(t, b, src)
			cursors[legacyCursorPrefix+src] = v
			fx.stamped[src] = append(fx.stamped[src], legacyStamp{v, state})
		}
		stampLegacy(t, b, fx.aria, cursors)
	}
	for _, more := range also {
		more(b, fx)
	}
	if err := b.Remove(dead, false); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.LibrettosOut = false
	if err := writeSchema(dir, f); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	return fx
}

func writeLegacyLibrettoTail(t *testing.T, b *XwalBackend, source string, records int) {
	t.Helper()
	lib, err := OpenForm(&stumpFormLog{store: b.store, stump: legacyLibrettoPrefix + trimSigil(source)})
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	for i := 0; i < records; i++ {
		key := fmt.Sprintf("k%d", i%7)
		v, err := b.ApplyForm(source, setPatch(map[string]string{key: fmt.Sprintf("r%d", i)}))
		if err != nil {
			t.Fatal(err)
		}
		if i%3 != 2 {
			continue
		}
		src, _ := b.form(source)
		got, _ := src.Snapshot()
		set := map[string]json.RawMessage{legacyLibrettoAtKey: json.RawMessage(strconv.FormatUint(v, 10))}
		for k, raw := range got.All() {
			if !form.HarnessKey(k) {
				set[k] = raw
			}
		}
		if _, _, err := lib.ApplyEffectPrivileged(form.Build(form.Snapshot{}, set, nil), 0); err != nil {
			t.Fatal(err)
		}
	}
}

func requireFolded(t *testing.T, fx legacyFixture, b *XwalBackend) {
	t.Helper()
	for _, src := range fx.live {
		if b.store.trunks.IsStump(legacyLibrettoPrefix + trimSigil(src)) {
			t.Fatalf("the libretto of live form %s is still on disk", src)
		}
	}
	if !b.store.trunks.IsStump(legacyLibrettoPrefix + trimSigil(fx.dead)) {
		t.Fatal("the libretto of a deleted form went before its studier was delivered the death")
	}
	log, err := b.OpenFigIR(fx.aria)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, e := range log.Read() {
		for src, v := range e.StudyVersions {
			want := fx.stamped[src][seen[src]]
			seen[src]++
			if src == fx.dead && v != want.version {
				t.Fatalf("a deleted form's stamp moved: %d, want the libretto's %d", v, want.version)
			}
			s, err := b.Studied(src)
			if err != nil {
				t.Fatalf("%s unreadable after the fold: %v", src, err)
			}
			got, err := s.StateAt(v)
			if err != nil {
				t.Fatalf("%s at %d: %v", src, v, err)
			}
			if userKeys(got) != want.state {
				t.Fatalf("%s: the stamp %d reads %s, the libretto showed %s", src, v, userKeys(got), want.state)
			}
		}
	}
	for _, src := range append(append([]string(nil), fx.live...), fx.dead) {
		if seen[src] != len(fx.stamped[src]) {
			t.Fatalf("%s stamped %d records, read back %d", src, len(fx.stamped[src]), seen[src])
		}
	}
}

// The form was deleted before the upgrade and its studier has had no turn
// since: nothing indexes that study, so only the declaration says that the
// stump is still owed.
func TestADeadFormsLibrettoStaysUntilNobodyDeclaresIt(t *testing.T) {
	dir := t.TempDir()
	fx := buildLegacyStore(t, dir)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	stands := func() bool { return b.store.trunks.IsStump(legacyLibrettoPrefix + trimSigil(fx.dead)) }
	settle := func() {
		b.ReconcileStudyIndex()
		b.CollectHusks()
	}
	declare := form.Build(form.Snapshot{}, map[string]json.RawMessage{
		form.StudyPath(fx.dead):                         json.RawMessage("true"),
		form.StudyGlobPath(fx.dead, form.WholeFormGlob): json.RawMessage("true"),
	}, nil)
	if _, err := b.declareStudyPaths(fx.aria, declare); err != nil {
		t.Fatal(err)
	}
	settle()
	settle()
	if !stands() {
		t.Fatal("the libretto of a dead form was collected under a studier that still declares it")
	}
	last := fx.stamped[fx.dead][len(fx.stamped[fx.dead])-1]
	s, err := b.Studied(fx.dead)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.StateAt(last.version); err != nil || userKeys(got) != last.state {
		t.Fatalf("the dead form at its last stamp reads %s (%v), want %s", userKeys(got), err, last.state)
	}
	if _, err := b.DropForm(fx.aria, fx.dead); err != nil {
		t.Fatal(err)
	}
	settle()
	if stands() {
		t.Fatal("the libretto of a dead form nobody declares was not collected")
	}
}

func TestADeadFormsLibrettoStaysWhileABoundFormCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	fx := buildLegacyStore(t, dir)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	blind := newWatchers(t, b, 2)[1]
	if _, err := b.DropForm(fx.aria, fx.dead); err != nil {
		t.Fatal(err)
	}
	b.dropForm(blind)
	b.forgetReadable(blind)
	check := b.checkChannel
	b.checkChannel = func(node, channel string) error {
		if node == blind {
			return errors.New("unreadable")
		}
		return check(node, channel)
	}
	stands := func() bool { return b.store.trunks.IsStump(legacyLibrettoPrefix + trimSigil(fx.dead)) }
	if b.CollectHusks(); !stands() {
		t.Fatal("the libretto of a dead form was collected while a bound form that may study it cannot be read")
	}
	b.checkChannel = check
	if b.CollectHusks(); stands() {
		t.Fatal("the libretto of a dead form was not collected once every bound form reads again")
	}
}

func TestLibrettosFoldIntoTheirForms(t *testing.T) {
	dir := t.TempDir()
	fx := buildLegacyStore(t, dir)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	requireFolded(t, fx, b)
	f, _ := readSchema(dir)
	if !f.LibrettosOut {
		t.Fatal("the fold did not record itself")
	}
}

func TestLibrettoFoldChild(t *testing.T) {
	dir := os.Getenv("LIBRETTO_FOLD_STORE")
	if dir == "" {
		t.Skip("child half of TestLibrettoFoldSurvivesAKillAnywhere")
	}
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
}

func runFoldChild(t *testing.T, dir string, killAfter time.Duration) time.Duration {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", "^TestLibrettoFoldChild$")
	cmd.Env = append(os.Environ(), "LIBRETTO_FOLD_STORE="+dir)
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if killAfter > 0 {
		select {
		case <-done:
			return time.Since(start)
		case <-time.After(killAfter):
			_ = cmd.Process.Signal(syscall.SIGKILL)
			<-done
			return time.Since(start)
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("the fold child failed: %v", err)
	}
	return time.Since(start)
}

func TestLibrettoFoldSurvivesAKillAnywhere(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the test binary")
	}
	base := t.TempDir()
	fx := buildLegacyStore(t, base)
	calib := filepath.Join(t.TempDir(), "calib")
	copyTree(t, base, calib)
	whole := runFoldChild(t, calib, 0)
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	for trial := 0; trial < 12; trial++ {
		dir := filepath.Join(t.TempDir(), "s")
		copyTree(t, base, dir)
		for kills := 0; kills <= trial%3; kills++ {
			runFoldChild(t, dir, time.Duration(rng.Int63n(int64(whole)))+time.Millisecond)
		}
		b, err := NewXwalBackend(dir, legacySegment)
		if err != nil {
			t.Fatalf("trial %d: the store does not open after the kills: %v", trial, err)
		}
		f := fx
		f.dir = dir
		requireFolded(t, f, b)
		b.Close()
	}
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if out, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
		t.Fatalf("copy: %v: %s", err, out)
	}
}

func compactLiveSources(t *testing.T, fx legacyFixture) {
	t.Helper()
	b, err := NewXwalBackend(fx.dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, src := range fx.live {
		head, err := b.FormVersion(src)
		if err != nil {
			t.Fatal(err)
		}
		for key, n := range b.store.trunks.Nodes() {
			if n.Trunk != src {
				continue
			}
			if _, err := b.store.trunks.RetainBelow(key, chanForm, head, false); err != nil {
				t.Fatal(err)
			}
		}
		b.dropForm(src)
		if _, err := b.FormStateAt(src, fx.stamped[src][0].version); err == nil {
			t.Fatalf("%s kept its early history: the fixture does not compact", src)
		}
	}
	f, err := readSchema(fx.dir)
	if err != nil {
		t.Fatal(err)
	}
	f.LibrettosOut = false
	if err := writeSchema(fx.dir, f); err != nil {
		t.Fatal(err)
	}
}

func TestAFoldKeepsWhatALibrettoShowedOfAFormWhoseHistoryWasCompacted(t *testing.T) {
	dir := t.TempDir()
	fx := buildLegacyStore(t, dir)
	compactLiveSources(t, fx)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	log, err := b.OpenFigIR(fx.aria)
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]form.Snapshot{}
	lastLT := uint64(0)
	seen := map[string]int{}
	for _, e := range log.Read() {
		if len(e.StudyVersions) == 0 {
			continue
		}
		for src := range e.StudyVersions {
			ps, _, _, ok := b.StudyWindow(fx.aria, lastLT, e.LT, src)
			if !ok {
				t.Fatalf("record %d has no kept window for %s", e.LT, src)
			}
			state[src] = form.Fold(state[src], ps)
			want := fx.stamped[src][seen[src]]
			seen[src]++
			if got := userKeys(state[src]); got != want.state {
				t.Fatalf("%s at record %d: kept rows fold to %s, the libretto showed %s", src, e.LT, got, want.state)
			}
		}
		lastLT = e.LT
	}
}

const legacySegment = 4 << 10

func sweptLibrettoStore(t *testing.T, alsoLive bool) (dir, aria, gone, kept string) {
	t.Helper()
	dir = t.TempDir()
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	aria = newWatchers(t, b, 1)[0]
	gone, _, err = b.CreateForm("", setPatch(map[string]string{"brief": "dropped"}))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if _, err := b.ApplyForm(gone, setPatch(map[string]string{fmt.Sprintf("pre%d", i): "x"})); err != nil {
			t.Fatal(err)
		}
	}
	writeLegacyLibretto(t, b, gone)
	writeLegacyLibrettoTail(t, b, gone, 9)
	stamps := map[string]uint64{}
	vg, _ := librettoState(t, b, gone)
	stamps[legacyCursorPrefix+gone] = vg
	if alsoLive {
		kept, _, err = b.CreateForm("", setPatch(map[string]string{"brief": "studied"}))
		if err != nil {
			t.Fatal(err)
		}
		writeLegacyLibretto(t, b, kept)
		vk, _ := librettoState(t, b, kept)
		stamps[legacyCursorPrefix+kept] = vk
	}
	stampLegacy(t, b, aria, stamps)
	if err := b.store.CollectStump(legacyLibrettoPrefix + trimSigil(gone)); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.LibrettosOut = false
	if err := writeSchema(dir, f); err != nil {
		t.Fatal(err)
	}
	b.Close()
	return dir, aria, gone, kept
}

func TestTheFoldSettlesAStudyWhoseLibrettoWasSwept(t *testing.T) {
	dir, aria, gone, _ := sweptLibrettoStore(t, false)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatalf("the fold refused a store whose dropped study's libretto was swept: %v", err)
	}
	defer b.Close()
	if rep := b.LastLibrettoFold(); rep.Swept != 1 || rep.StampsDropped == 0 {
		t.Fatalf("fold report %+v, want one swept study and its stamps dropped", rep)
	}
	log, _ := b.OpenFigIR(aria)
	for _, e := range log.Read() {
		if at, ok := e.StudyVersions[gone]; ok {
			t.Fatalf("record %d still stamps the swept study at %d, read as a version of the form", e.LT, at)
		}
	}
}

func TestTheFoldDecidesPerStudy(t *testing.T) {
	dir, aria, gone, kept := sweptLibrettoStore(t, true)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatalf("the fold refused a store with a swept libretto beside a live one: %v", err)
	}
	defer b.Close()
	rep := b.LastLibrettoFold()
	if rep.Swept != 1 || rep.Materialized != 1 || rep.Folded != 1 {
		t.Fatalf("fold report %+v, want one swept, one materialized, one folded", rep)
	}
	log, _ := b.OpenFigIR(aria)
	sawKept := false
	for _, e := range log.Read() {
		if _, ok := e.StudyVersions[gone]; ok {
			t.Fatal("the swept study's stamp survived")
		}
		if _, ok := e.StudyVersions[kept]; ok {
			sawKept = true
		}
	}
	if !sawKept {
		t.Fatal("the live study's stamp was dropped with the swept one")
	}
}

func TestTheFoldOnARealStoreCopy(t *testing.T) {
	dir := os.Getenv("FORMS_FOLD_SNAPSHOT")
	if dir == "" {
		t.Skip("FORMS_FOLD_SNAPSHOT names a reflink copy of a real store; never the original")
	}
	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.LibrettosOut = false
	if err := writeSchema(dir, f); err != nil {
		t.Fatal(err)
	}
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatalf("the fold refused the store copy: %v", err)
	}
	defer b.Close()
	rep := b.LastLibrettoFold()
	t.Logf("fold on %s: folded %d, husks %d, studies materialized %d, studies swept %d, stamps dropped %d",
		dir, rep.Folded, rep.Husks, rep.Materialized, rep.Swept, rep.StampsDropped)
	if rep.Swept == 0 {
		t.Log("this copy holds no swept libretto: the swept path was not exercised")
	}
}
