package figaro_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/stretchr/testify/require"
)

func TestACastOntoAKeyedStudyOfTheRoleIsRefusedAndKeepsTheKeys(t *testing.T) {
	a, backend, _ := fuzzAgent(t, &gateProvider{name: "keyed"}, nil)
	roleID, _, err := backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"the role"`)}, nil))
	require.NoError(t, err)
	_, err = a.Study(roleID, []string{"name"})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, err = a.Cast(ctx, roleID, nil)
	require.Error(t, err, "a cast widened a keyed study of the role to the whole form")

	snap, err := backend.FormState(a.ID())
	require.NoError(t, err)
	require.Equal(t, []string{"name"}, form.StudyKeys(snap, roleID))
}

func TestACastWhoseStudyIsWithheldPointsTheRoleHereWithoutStudyingIt(t *testing.T) {
	a, backend, _ := fuzzAgent(t, &gateProvider{name: "withheld"}, nil)
	roleID, _, err := backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"the role"`)}, nil))
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(authz.WithCastStudyWithheld(context.Background(), "no read"), 8*time.Second)
	defer cancel()
	_, err = a.Cast(ctx, roleID, nil)
	require.NoError(t, err)

	role, err := backend.FormState(roleID)
	require.NoError(t, err)
	target, _ := role.Get("target-aria")
	want, _ := json.Marshal(a.ID())
	require.Equal(t, string(want), string(target))
	snap, err := backend.FormState(a.ID())
	require.NoError(t, err)
	require.NotContains(t, form.Studies(snap), roleID)
}
