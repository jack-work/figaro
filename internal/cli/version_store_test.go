package cli

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

// A deploy diffs the store this binary writes against the one on disk or a
// newer build's, offline, from version -j.
func TestVersionJSONCarriesTheStoreFingerprint(t *testing.T) {
	t.Setenv("FIGARO_RUNTIME_DIR", t.TempDir())
	t.Setenv("FIGARO_CONFIG_DIR", t.TempDir())
	t.Setenv("FIGARO_TROUPE", "")
	out := captureStdout(t, func() { runVersion(true) })
	var got struct {
		Store *rpc.StoreFingerprint `json:"store"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("version -j: %v\n%s", err, out)
	}
	if got.Store == nil {
		t.Fatalf("version -j carries no store fingerprint:\n%s", out)
	}
	if want := store.Fingerprint(); !reflect.DeepEqual(*got.Store, want) {
		t.Fatalf("version -j store = %+v, this build's is %+v", *got.Store, want)
	}
}
