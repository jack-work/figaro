package angelus

import (
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/store"
)

// #220: doctor admission named a child whose ttl had run out as drift, which
// read as the slot still being held.
func TestAdmissionDoesNotReportAChildPastItsTTLAsDrift(t *testing.T) {
	hs, b, _, kid := oneSlotParent(t)
	applyKeys(t, b, kid, map[string]any{store.SystemTTLKey: "1h"})
	meta, err := b.Meta(kid)
	if err != nil {
		t.Fatal(err)
	}
	meta.CreatedAtMS = time.Now().Add(-2 * time.Hour).UnixMilli()
	if err := b.SetMeta(kid, meta); err != nil {
		t.Fatal(err)
	}
	requireCacheMatchesTree(t, hs, "the child's ttl ran out")
}
