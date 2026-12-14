package catalog

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPickerHintsHideOnlyRowsWithoutDiscoveryStatus(t *testing.T) {
	r, err := New(Mapping{List: "data", Visible: []string{"model_picker_enabled"}}, nil)
	require.NoError(t, err)
	listed, _, err := r.Page(strings.NewReader(`{"data":[
		{"id":"generic-hidden","model_picker_enabled":false},
		{"id":"discovered","model_picker_enabled":false,"rou2_discovery":{"state":"listed","source":"chatgpt_native_models","scope":"account_reported","fetched_at":null,"stale":false}},
		{"id":"unsupported","model_picker_enabled":false,"rou2_adapter":{"state":"unsupported","reasons":["unsupported_protocol"],"protocol":"realtime","evidence":[]}}]}`))
	require.NoError(t, err)
	require.Len(t, listed, 3)
	require.True(t, listed[0].Hidden)
	require.False(t, listed[1].Hidden)
	require.Empty(t, listed[1].Source("hidden"))
	require.False(t, listed[2].Hidden)

	native, err := New(Mapping{List: "models", ID: []string{"slug"}, Visible: []string{"model_picker_enabled"}}, nil)
	require.NoError(t, err)
	rows, _, err := native.NativePage(strings.NewReader(`{"models":[{"slug":"future","model_picker_enabled":false}]}`))
	require.NoError(t, err)
	require.False(t, rows[0].Hidden)
}
