package cli

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	figaro "github.com/jack-work/figaro"
	"github.com/stretchr/testify/require"
)

var exactDocShow = regexp.MustCompile("figaro show (\\S+) --exact")

// The recipe names only addresses that show --exact parses.
func TestExactExportRecipeUsesShowExact(t *testing.T) {
	doc, err := fs.ReadFile(figaro.Skills, "skills/figaro/reference/exact-export.md")
	require.NoError(t, err)
	uses := exactDocShow.FindAllStringSubmatch(string(doc), -1)
	require.Len(t, uses, 2)
	fill := strings.NewReplacer("<id>", "abc12345", "<turn>", "7", "<block>", "2")
	for _, use := range uses {
		_, err := parseExactTarget(fill.Replace(use[1]), nil)
		require.NoError(t, err, use[0])
	}
}
