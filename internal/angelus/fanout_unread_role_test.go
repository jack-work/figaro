package angelus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func heldRoleRig(t *testing.T, limit any) (a *Angelus, fault *FormFault, dir, holder, role string) {
	t.Helper()
	dir = t.TempDir()
	b, err := store.NewXwalBackend(dir, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	outfit, err := b.CreateOutfit("o", form.Patch{})
	require.NoError(t, err)
	holder, err = b.CreateConversation(outfit)
	require.NoError(t, err)
	role, _, err = b.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"seat"`)}, nil))
	require.NoError(t, err)
	applyKeys(t, b, role, map[string]any{"target-aria": holder, form.FanoutMaxChildrenKey: limit})
	fault = NewFormFault(b)
	return &Angelus{Backend: fault}, fault, dir, holder, role
}

// A holder is held to the limit on its role. When the role cannot be read
// nobody knows that limit, which is not the same as none.
func TestTheLimitOfAnUnreadRoleIsAnError(t *testing.T) {
	a, fault, _, holder, role := heldRoleRig(t, 1)
	fault.SeedRoles(context.Background(), 0)
	fault.Break(role)
	_, _, err := a.fanoutLimit(holder)
	require.ErrorIs(t, err, errFormFault)
	require.ErrorContains(t, err, role)

	fault.Heal()
	n, limited, err := a.fanoutLimit(holder)
	require.NoError(t, err)
	require.True(t, limited)
	require.Equal(t, 1, n)
}

func TestALimitOnARoleThatIsNoNumberIsAnError(t *testing.T) {
	a, fault, _, holder, role := heldRoleRig(t, "many")
	fault.SeedRoles(context.Background(), 0)
	_, _, err := a.fanoutLimit(holder)
	require.ErrorContains(t, err, role)
	require.True(t, strings.Contains(err.Error(), "many"), "%v", err)
}

// The index of roles is filled in the background after a start. Until then
// the forms themselves are asked.
func TestTheLimitOfARoleHoldsBeforeTheRoleIndexIsSeeded(t *testing.T) {
	_, fault, dir, holder, _ := heldRoleRig(t, 1)
	require.NoError(t, fault.Close())
	b, err := store.NewXwalBackend(dir, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	a := &Angelus{Backend: b}
	_, ready := a.roles()
	require.False(t, ready, "the test needs an index that is not seeded")
	n, limited, err := a.fanoutLimit(holder)
	require.NoError(t, err)
	require.True(t, limited)
	require.Equal(t, 1, n)
}
