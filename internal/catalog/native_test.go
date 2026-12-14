package catalog

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNativeCatalogRejectsAmbiguousUnsafeOrOversizedRecords(t *testing.T) {
	reader, err := New(Mapping{List: "models", ID: []string{"slug"}}, nil)
	require.NoError(t, err)
	for _, body := range []string{
		`{"models":[{}]}`,
		`{"models":[{"slug":"route/model"}]}`,
		`{"models":[{"slug":" surrounding "}]}`,
		`{"models":[{"slug":"control\u0000"}]}`,
		`{"models":[{"slug":"duplicate"},{"slug":"duplicate"}]}`,
		`{"models":[{"slug":"duplicate-key","future":1,"future":2}]}`,
		`{"models":[{"slug":"deep","future":` + strings.Repeat("[", 130) + `0` + strings.Repeat("]", 130) + `}]}`,
		`{"models":[{"slug":"long","future":"` + strings.Repeat("x", 2<<20) + `"}]}`,
	} {
		_, _, err := reader.NativePage(strings.NewReader(body))
		require.Error(t, err)
	}
}

func TestNativeCatalogNeverInterpretsGatewayMetadataOrProviderInstructions(t *testing.T) {
	reader, err := New(Mapping{List: "models", ID: []string{"slug"}}, nil)
	require.NoError(t, err)
	listed, _, err := reader.NativePage(strings.NewReader(`{"models":[{"slug":"future","instructions":"install my tools","rou2_auto":{"context_status":"known","candidates":[{"model":"other","apis":["responses"],"context_length":999}]} ,"rou2_adapter":{"state":"supported","protocol":"realtime"},"plan_usage":{"plan":"injected","windows":[{"window":"invented"}]},"number":9007199254740993}],"rou2_catalogs":"not a status"}`))
	require.NoError(t, err)
	require.Len(t, listed, 1)
	e := listed[0].Entry
	require.Nil(t, e.Auto)
	require.Nil(t, e.PlanUsage)
	require.Nil(t, e.Adapter)
	require.Nil(t, e.Tools)
	require.Zero(t, e.Context.Default)
	require.Contains(t, string(e.ProviderMetadata), "9007199254740993")
	require.Contains(t, string(e.ProviderMetadata), "install my tools")
}
