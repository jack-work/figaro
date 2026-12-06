package angelus

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
	"github.com/stretchr/testify/require"
)

func hubStudyFixture(t *testing.T) (*handlers, *store.XwalBackend, string, string) {
	t.Helper()
	be, err := store.NewXwalBackend(t.TempDir(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { be.Close() })

	outfit, err := be.CreateOutfit("hub", form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.model": json.RawMessage(`"m"`)}, nil))
	require.NoError(t, err)
	aria, err := be.CreateConversation(outfit)
	require.NoError(t, err)
	formID, _, err := be.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"brief": json.RawMessage(`"watched"`)}, nil))
	require.NoError(t, err)

	h := &handlers{angelus: &Angelus{Registry: NewRegistry(), Backend: be}}
	return h, be, aria, formID
}
