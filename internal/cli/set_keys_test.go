package cli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func TestASetAnswerWithoutTheAppliedPatchNamesItsKeysFromTheList(t *testing.T) {
	withheld := rpc.SetResponse{OK: true, Set: []string{"notes.a"}, Remove: []string{"notes.b"}, Outcome: rpc.OutcomeApplied}
	require.Equal(t, []string{"notes.a"}, setKeys(withheld))

	applied := form.Build(form.Snapshot{}, map[string]json.RawMessage{"notes.c": json.RawMessage(`1`)}, nil)
	require.Equal(t, []string{"notes.c"}, setKeys(rpc.SetResponse{OK: true, Applied: applied, Set: []string{"stale"}}))
}
