package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/stretchr/testify/require"
)

// testdata/ls_roles/picker.json states every input of the role picker plain
// ls runs (listing rows, the attended aria, its studies, -a) and the block it
// must draw.
func TestPickRolesFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "ls_roles", "picker.json"))
	require.NoError(t, err)
	var fx struct {
		Cases []struct {
			Name     string                   `json:"name"`
			Attended string                   `json:"attended"`
			Studies  []string                 `json:"studies"`
			All      bool                     `json:"all"`
			Rows     []rpc.FigaroInfoResponse `json:"rows"`
			Want     struct {
				Picks [][2]string `json:"picks"`
				More  int         `json:"more"`
				Block *[]string   `json:"block"`
			} `json:"want"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &fx))
	require.NotEmpty(t, fx.Cases)
	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			picks, more := pickRoles(c.Rows, c.Attended, c.Studies, c.All)
			got := [][2]string{}
			for _, p := range picks {
				got = append(got, [2]string{p.Role.ID, p.Why})
			}
			want := c.Want.Picks
			if want == nil {
				want = [][2]string{}
			}
			require.Equal(t, want, got, "picks")
			require.Equal(t, c.Want.More, more, "more")
			if c.Want.Block != nil {
				lines := roleBlockLines(picks, namesOf(c.Rows))
				if lines == nil {
					lines = []string{}
				}
				require.Equal(t, *c.Want.Block, lines, "block")
			}
		})
	}
}
