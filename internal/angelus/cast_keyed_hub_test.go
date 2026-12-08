package angelus

import (
	"context"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/stretchr/testify/require"
)

func TestAHubCastOntoAKeyedStudyOfTheRoleIsRefusedAndKeepsTheKeys(t *testing.T) {
	h, be, aria, roleID := hubStudyFixture(t)
	_, err := h.studyForHub(aria, roleID, []string{"brief"}, false)
	require.NoError(t, err)

	_, err = h.castForHub(context.Background(), aria, rpc.CastRequest{FormID: roleID})
	require.Error(t, err, "a cast widened a keyed study of the role to the whole form")

	snap, err := be.FormState(aria)
	require.NoError(t, err)
	require.Equal(t, []string{"brief"}, form.StudyKeys(snap, roleID))
}
