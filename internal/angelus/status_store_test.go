package angelus

import (
	"context"
	"reflect"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

// A live daemon reports the store it writes, so a deploy can tell whether
// the build it is about to start would migrate it.
func TestStatusCarriesTheStoreFingerprint(t *testing.T) {
	hs := authzHandlers(t)
	out, err := hs.Map[rpc.MethodStatus](inProcess(context.Background()), []byte(`{"skip_mem":true}`))
	if err != nil {
		t.Fatal(err)
	}
	st := out.(rpc.StatusResponse)
	if st.Store == nil {
		t.Fatal("status carries no store fingerprint")
	}
	if want := store.Fingerprint(); !reflect.DeepEqual(*st.Store, want) {
		t.Fatalf("status store = %+v, this build's is %+v", *st.Store, want)
	}
}
