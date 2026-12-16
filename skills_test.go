package figaro

import (
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

const privateInfrastructureWords = `keel|kc|captains-log|cl|gluck|kelliher|spain|merlin|cheroot|authelia|lldap|umbral|tailnet|tailscale`

var privateInfrastructure = regexp.MustCompile(`(?i)\b(` + privateInfrastructureWords + `)\b|\.ts\.net\b|\b100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.[0-9]{1,3}\.[0-9]{1,3}\b`)

type allowedPhrase struct {
	File   string
	Phrase string
	Why    string
}

var allowedPrivateInfrastructurePhrases = []allowedPhrase{}

func privateInfrastructureHits(fsys fs.FS, allowed []allowedPhrase) ([]string, error) {
	var hits []string
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		for n, line := range strings.Split(string(body), "\n") {
			if !privateInfrastructure.MatchString(line) || excused(path, line, allowed) {
				continue
			}
			for _, word := range privateInfrastructure.FindAllString(line, -1) {
				hits = append(hits, fmt.Sprintf("%s:%d: %s", path, n+1, word))
			}
		}
		return nil
	})
	return hits, err
}

func excused(path, line string, allowed []allowedPhrase) bool {
	for _, a := range allowed {
		if a.File == path && strings.Contains(line, a.Phrase) {
			return true
		}
	}
	return false
}

func TestTheShippedSkillNamesNoPrivateInfrastructure(t *testing.T) {
	for _, a := range allowedPrivateInfrastructurePhrases {
		require.NotEmpty(t, a.Why, "%s:%q needs a reason", a.File, a.Phrase)
		require.Regexp(t, privateInfrastructure, a.Phrase, "%s:%q excuses nothing", a.File, a.Phrase)
	}
	hits, err := privateInfrastructureHits(Skills, allowedPrivateInfrastructurePhrases)
	require.NoError(t, err)
	require.Empty(t, hits, "skills/figaro ships to every user: write these generically (example.org, alice), or move them to a local skill")
}

func TestPrivateInfrastructureScan(t *testing.T) {
	cases := []struct {
		name    string
		files   map[string]string
		allowed []allowedPhrase
		want    []string
	}{
		{
			name:  "generic text passes",
			files: map[string]string{"a.md": "Push to https://git.example.org as alice.\nclose the keelson\n"},
		},
		{
			name:  "a planted hit fails",
			files: map[string]string{"a.md": "intro\nPublish it with `kc link` on Keel.\n"},
			want:  []string{"a.md:2: kc", "a.md:2: Keel"},
		},
		{
			name:  "owner name in any case",
			files: map[string]string{"d/b.md": "duke-title = \"GLUCK\"\n"},
			want:  []string{"d/b.md:1: GLUCK"},
		},
		{
			name:  "tailnet address and hostname",
			files: map[string]string{"c.toml": "base_url = \"http://100.103.40.20:9110/v1\"\nhost = \"box.tail1234.ts.net\"\nlan = \"100.63.0.1\"\n"},
			want:  []string{"c.toml:1: 100.103.40.20", "c.toml:2: .ts.net"},
		},
		{
			name:    "the allow list excuses its exact file and phrase",
			files:   map[string]string{"a.md": "the cl flag of a compiler\n"},
			allowed: []allowedPhrase{{File: "a.md", Phrase: "the cl flag", Why: "a compiler flag, not the tool"}},
		},
		{
			name:    "the allow list excuses nothing in another file",
			files:   map[string]string{"a.md": "the cl flag\n", "b.md": "the cl flag\n"},
			allowed: []allowedPhrase{{File: "a.md", Phrase: "the cl flag", Why: "a compiler flag, not the tool"}},
			want:    []string{"b.md:1: cl"},
		},
		{
			name:    "the allow list excuses nothing on another line",
			files:   map[string]string{"a.md": "the cl flag\nrun cl tag\n"},
			allowed: []allowedPhrase{{File: "a.md", Phrase: "the cl flag", Why: "a compiler flag, not the tool"}},
			want:    []string{"a.md:2: cl"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{}
			for path, body := range tc.files {
				fsys[path] = &fstest.MapFile{Data: []byte(body)}
			}
			hits, err := privateInfrastructureHits(fsys, tc.allowed)
			require.NoError(t, err)
			require.ElementsMatch(t, tc.want, hits)
		})
	}
}
