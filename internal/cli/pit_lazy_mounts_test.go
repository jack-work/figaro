package cli

import (
	"strings"
	"testing"
	"time"
)

func gatedMounts(f *fakeMounts, release <-chan struct{}) mountOpener {
	return func(addr string) (*formView, actOn, func(), <-chan struct{}, error) {
		<-release
		return f.open(addr)
	}
}

func itemsLocked(in *interactiveInput, v *formView) []pitRow {
	in.mu.Lock()
	defer in.mu.Unlock()
	return v.Items(160)
}

func lazyRig(t *testing.T, release <-chan struct{}) (*interactiveInput, *livelogTurn, *formView, *fakeMounts) {
	t.Helper()
	o, err := topologyArgs(tokenize("ls"))
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeMounts()
	hint := *ariasHint
	hint.Mount, hint.Sort = "id", "-active_at"
	f.hint = &hint
	f.forms["@things"] = ariasLike()
	f.plain = map[string]bool{}
	for _, id := range []string{"aaa", "bbb", "ccc", "ddd"} {
		f.forms[id], f.plain[id] = figaroForm(id), true
	}
	v := indexView(f)
	v.topology, v.subject = o, attending("bbb")
	prepareSeek(v, gatedMounts(f, release))
	var out countingWriter
	in, lt := navInput(t, &out, true)
	in.mu.Lock()
	in.installLivePit("ls", v, false)
	in.mu.Unlock()
	return in, lt, v, f
}

func TestThePitPaintsWithALoadingRowWhileTheMountIsStillOpening(t *testing.T) {
	release := make(chan struct{})
	in, _, v, f := lazyRig(t, release)
	loading := false
	for _, r := range itemsLocked(in, v) {
		loading = loading || strings.Contains(r.str(), "loading")
	}
	if !loading {
		t.Fatalf("no loading row while the opener blocks: %v", opened(f))
	}
	close(release)
}

func TestTheAttendedRowIsSelectedOnceTheBlockedMountArrives(t *testing.T) {
	release := make(chan struct{})
	in, lt, v, f := lazyRig(t, release)
	close(release)
	f.waitOpened(t, 1)
	want := "here" + mountSep + "arias.top.forks.mid"
	deadline := time.After(5 * time.Second)
	for {
		itemsLocked(in, v)
		if selectedID(in, lt) == want {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("selected %q after the mount arrived, want %q", selectedID(in, lt), want)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestAMountThatArrivesAfterThePitClosedIsClosed(t *testing.T) {
	release := make(chan struct{})
	in, _, v, f := lazyRig(t, release)
	itemsLocked(in, v)
	v.Close()
	close(release)
	f.waitOpened(t, 1)
	deadline := time.After(5 * time.Second)
	for {
		f.mu.Lock()
		closed := len(f.closed)
		f.mu.Unlock()
		if closed >= 1 {
			return
		}
		select {
		case <-deadline:
			t.Fatal("a late mount stayed open after the pit closed")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestTheLsPitReadyHookOpensNoMountItself(t *testing.T) {
	p, ok, err := topologyFormPit([]string{"ls"})
	if !ok || err != nil {
		t.Fatalf("ls pit: %v %v", ok, err)
	}
	f := newFakeMounts()
	hint := *ariasHint
	hint.Mount, hint.Sort = "id", "-active_at"
	f.hint = &hint
	f.forms["@things"] = ariasLike()
	v := indexView(f)
	v.subject = attending("bbb")
	var out countingWriter
	in, _ := navInput(t, &out, true)
	p.ready(in, v)
	if len(v.mounts) != 0 || v.opener == nil || !v.seeks {
		t.Fatalf("ready dialled: mounts=%d opener=%v seeks=%v", len(v.mounts), v.opener != nil, v.seeks)
	}
}
