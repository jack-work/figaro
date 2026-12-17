package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/form"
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

// testdata/ls_roles/plain.json states both listings plain ls reads and what it
// prints from each: rows and the refusal line from the plain one, the role
// block from the global one.
func TestPlainListingFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "ls_roles", "plain.json"))
	require.NoError(t, err)
	var fx struct {
		Cases []struct {
			Name     string            `json:"name"`
			Attended string            `json:"attended"`
			Studies  []string          `json:"studies"`
			All      bool              `json:"all"`
			Plain    rpc.ListResponse  `json:"plain"`
			Global   *rpc.ListResponse `json:"global"`
			Want     struct {
				Arias      []string    `json:"arias"`
				Refused    int         `json:"refused"`
				RefusedWhy string      `json:"refused_why"`
				Picks      [][2]string `json:"picks"`
				More       int         `json:"more"`
				RoleCount  *int        `json:"role_count"`
			} `json:"want"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &fx))
	require.NotEmpty(t, fx.Cases)
	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			v := plainListing(&c.Plain, c.Global, c.Attended, c.Studies, c.All, 1000)
			arias := []string{}
			for _, f := range v.Arias {
				arias = append(arias, f.ID)
			}
			picks := [][2]string{}
			for _, p := range v.Roles {
				picks = append(picks, [2]string{p.Role.ID, p.Why})
			}
			require.Equal(t, c.Want.Arias, arias, "arias")
			require.Equal(t, c.Want.Refused, v.Refused, "refused")
			require.Equal(t, c.Want.RefusedWhy, v.RefusedWhy, "refused why")
			require.Equal(t, c.Want.Picks, picks, "picks")
			require.Equal(t, c.Want.More, v.MoreRoles, "more")
			if c.Want.RoleCount != nil {
				require.Equal(t, *c.Want.RoleCount, v.RoleCount, "role count")
			}
		})
	}
}

func TestStudiesOfFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "ls_roles", "studies_of.json"))
	require.NoError(t, err)
	var fx struct {
		Cases []struct {
			Name  string                     `json:"name"`
			State map[string]json.RawMessage `json:"state"`
			Want  []string                   `json:"want"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &fx))
	require.NotEmpty(t, fx.Cases)
	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			got := studiesOf(form.FromMap(c.State))
			if got == nil {
				got = []string{}
			}
			require.Equal(t, c.Want, got)
		})
	}
}
