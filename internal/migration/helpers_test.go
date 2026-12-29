package migration

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/store/storetest"
)

// pendingStore leaves a generation-2 store at state/arias with its repairs
// already recorded, so a start plans one-way steps and the live tree only
// changes if something writes it in place.
func pendingStore(t testing.TB, state string) map[string]string {
	t.Helper()
	live := filepath.Join(state, liveName)
	storetest.Conversation(t, live, 4)
	storetest.Generation(t, live, 2)
	if _, err := store.RunRepairs(live, nil); err != nil {
		t.Fatal(err)
	}
	return storetest.Print(t, live)
}

func options(state string) Options {
	return Options{State: state, Revision: "rev-a", Release: "0.0.0-test"}
}

func generation(t testing.TB, root string) int {
	t.Helper()
	g, _, err := store.StoreGeneration(root)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func requireMigrated(t testing.TB, state string) {
	t.Helper()
	d := dirs{state}
	if g, want := generation(t, d.live()), store.OldestImportableGeneration; g != want {
		t.Fatalf("arias is generation %d, want %d", g, want)
	}
	for _, p := range []string{d.next(), d.swap(), d.record(), filepath.Join(d.live(), idName)} {
		if ok, _ := exists(p); ok {
			t.Fatalf("%s outlived a committed migration", p)
		}
	}
	b := storetest.Open(t, d.live())
	storetest.Close(t, b)
}

func requireOld(t testing.TB, state string, before map[string]string) {
	t.Helper()
	d := dirs{state}
	if after := storetest.Print(t, d.live()); !maps.Equal(before, after) {
		t.Fatalf("arias is not as the old build wrote it:\n%s", diffPrint(before, after))
	}
	for _, p := range []string{d.next(), d.swap(), d.record()} {
		if ok, _ := exists(p); ok {
			t.Fatalf("%s outlived an undone migration", p)
		}
	}
}

func diffPrint(a, b map[string]string) string {
	out := ""
	for k, v := range a {
		if b[k] != v {
			out += "  " + k + ": " + v + " -> " + b[k] + "\n"
		}
	}
	for k, v := range b {
		if _, ok := a[k]; !ok {
			out += "  + " + k + ": " + v + "\n"
		}
	}
	return out
}

func prepare(t testing.TB, opt Options) Result {
	t.Helper()
	res, err := Prepare(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func onDisk(t testing.TB, path string) bool {
	t.Helper()
	ok, err := exists(path)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func writeFile(t testing.TB, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
