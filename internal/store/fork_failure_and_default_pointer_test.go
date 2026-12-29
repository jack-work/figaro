package store

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
)

func TestAForkDoesNotInheritItsParentsFailure(t *testing.T) {
	be, id, _ := newConversation(t)
	snap, err := be.FormState(id)
	require.NoError(t, err)
	_, err = be.ApplyFormPrivileged(id, form.RuntimeSet(snap, map[string]json.RawMessage{
		form.FailureReasonKey: json.RawMessage(`"HTTP 429"`), form.FailureCategoryKey: json.RawMessage(`"rate_limited"`),
	}))
	require.NoError(t, err)
	child, _, err := be.ForkWith(id, 0, birth("c"))
	require.NoError(t, err)
	board, err := be.FormState(child)
	require.NoError(t, err)
	for _, k := range form.FailureKeys {
		_, held := form.RuntimeGet(board, k)
		require.False(t, held, k)
	}
}

// A power cut can leave the pointer empty; no birth may depend on it for ever.
func TestAnUnreadableDefaultFormPointerIsReplaced(t *testing.T) {
	for _, left := range []string{"", "{", "{}"} {
		be, _, _ := newConversation(t)
		require.NoError(t, os.WriteFile(be.defaultFormPath(), []byte(left), 0o600))
		rec, err := be.LoadDefaultForm()
		require.NoError(t, err)
		require.Nil(t, rec)
		require.NoError(t, be.SaveDefaultForm(&DefaultFormRecord{FormID: "@f"}))
		rec, err = be.LoadDefaultForm()
		require.NoError(t, err)
		require.Equal(t, "@f", rec.FormID)
	}
}
