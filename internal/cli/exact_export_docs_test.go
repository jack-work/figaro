package cli

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	figaro "github.com/jack-work/figaro"
	"github.com/jack-work/figaro/api/aria"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
	"github.com/stretchr/testify/require"
)

type exactExportCase struct {
	Name         string          `json:"name"`
	Turn         int             `json:"turn"`
	Node         *int            `json:"node"`
	Page         json.RawMessage `json:"page"`
	Source       string          `json:"source"`
	Want         string          `json:"want"`
	Counts       string          `json:"counts"`
	Error        bool            `json:"error"`
	ErrorText    string          `json:"error_text"`
	Existing     *string         `json:"existing"`
	SamePath     bool            `json:"same_path"`
	Confirmation json.RawMessage `json:"confirmation"`
}

type exactExportPagingCase struct {
	Name   string `json:"name"`
	Blocks []struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		Repeat int    `json:"repeat"`
	} `json:"blocks"`
	Args      []string `json:"args"`
	WantError bool     `json:"error"`
	ErrorText string   `json:"error_text"`
	Node      *int     `json:"node"`
	WantNode  int      `json:"want_node"`
	Notice    string   `json:"notice"`
}

func TestExactExportRecipe(t *testing.T) {
	var fixture struct {
		Show struct {
			Messages []message.Message `json:"messages"`
			Turn     int               `json:"turn"`
			Want     string            `json:"want"`
		} `json:"show"`
		Publication struct {
			Path      string `json:"path"`
			Payload   string `json:"payload"`
			Unrelated string `json:"unrelated"`
			Staged    string `json:"staged"`
			Branch    string `json:"branch"`
		} `json:"publication"`
		Extract []exactExportCase       `json:"extract"`
		Render  []exactExportCase       `json:"render"`
		Paging  []exactExportPagingCase `json:"paging"`
	}
	raw, err := os.ReadFile("testdata/exact_export_docs.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &fixture))
	doc, err := fs.ReadFile(figaro.Skills, "skills/figaro/reference/exact-export.md")
	require.NoError(t, err)
	var programs []string
	for _, block := range strings.Split(string(doc), "```python\n")[1:] {
		programs = append(programs, strings.SplitN(block, "```", 2)[0])
	}
	require.Len(t, programs, 2)
	dir := t.TempDir()
	var scripts []string
	for i, program := range programs {
		path := filepath.Join(dir, strconv.Itoa(i)+".py")
		require.NoError(t, os.WriteFile(path, []byte(program), 0600))
		scripts = append(scripts, path)
	}

	for _, tc := range fixture.Extract {
		t.Run("extract/"+tc.Name, func(t *testing.T) {
			runExactExportCase(t, scripts[0], tc)
		})
	}
	for _, tc := range fixture.Render {
		t.Run("render/"+tc.Name, func(t *testing.T) {
			runExactExportCase(t, scripts[1], tc)
		})
	}
	for _, tc := range fixture.Paging {
		t.Run("paging/"+tc.Name, func(t *testing.T) {
			backend, id := store.NewTestAria(t, "exact-pages", message.Patch{})
			ir, err := backend.OpenFigIR(id)
			require.NoError(t, err)
			var content []message.Content
			for _, block := range tc.Blocks {
				content = append(content, message.Content{Type: message.ContentType(block.Type), Text: strings.Repeat(block.Text, block.Repeat)})
			}
			messages := []message.Message{
				{Role: message.RoleInput, TurnID: 7, Content: []message.Content{message.TextContent("Synthetic question")}},
				{Role: message.RoleOutput, TurnID: 7, Content: content},
				{Role: message.RoleInput, TurnID: 8, Content: []message.Content{message.TextContent("Next synthetic question")}},
			}
			for _, msg := range messages {
				_, err := ir.Append(arialog.Entry[message.Message]{Payload: msg})
				require.NoError(t, err)
			}
			_, runtime := serveBackend(t, backend)
			loaded := isolateColdStart(t, runtime)
			canonical := stdoutOf(t, func() {
				runShow(loaded, id, []string{"--before", "8", "--last", "1", "-j"})
			})
			var full aria.Page
			require.NoError(t, json.Unmarshal([]byte(canonical), &full))
			require.Len(t, full.Parts, 1)
			require.Equal(t, uint64(7), full.Parts[0].ID)
			require.Len(t, full.Parts[0].Nodes, len(content))
			ids := make(map[string]bool)
			for i, node := range full.Parts[0].Nodes {
				require.Equal(t, livedoc.NodeType(content[i].Type), node.Type)
				require.Equal(t, content[i].Text, node.Markdown)
				require.NotEmpty(t, node.ID)
				require.NotContains(t, ids, node.ID)
				ids[node.ID] = true
			}
			notice := stderrOf(t)
			wire := stdoutOf(t, func() { runShow(loaded, id, tc.Args) })
			if tc.Notice != "" {
				require.Contains(t, notice.String(), tc.Notice)
			}
			target := content[tc.WantNode].Text
			runExactExportCase(t, scripts[0], exactExportCase{
				Turn: 7, Page: json.RawMessage(wire), Confirmation: json.RawMessage(canonical),
				Error: tc.WantError, ErrorText: tc.ErrorText, Node: tc.Node, Want: target,
			})
		})
	}
	t.Run("publication-excludes-unrelated-stage", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("HOME", root)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_ALLOW_PROTOCOL", "file")
		t.Setenv("GIT_AUTHOR_NAME", "Synthetic Author")
		t.Setenv("GIT_AUTHOR_EMAIL", "author@example.invalid")
		t.Setenv("GIT_COMMITTER_NAME", "Synthetic Author")
		t.Setenv("GIT_COMMITTER_EMAIL", "author@example.invalid")
		run := func(name string, args ...string) string {
			out, err := exec.Command(name, args...).CombinedOutput()
			require.NoError(t, err, string(out))
			return strings.TrimSpace(string(out))
		}
		log := filepath.Join(root, ".captains-log")
		remote := filepath.Join(root, "remote.git")
		work := filepath.Join(root, "work")
		bin := filepath.Join(root, "bin")
		require.NoError(t, os.MkdirAll(work, 0700))
		require.NoError(t, os.MkdirAll(bin, 0700))
		require.NoError(t, os.WriteFile(filepath.Join(work, "reply.exact.md"), []byte(fixture.Publication.Payload), 0600))
		run("git", "init", "-b", fixture.Publication.Branch, log)
		run("git", "-C", log, "commit", "--allow-empty", "-m", "Synthetic base")
		run("git", "init", "--bare", remote)
		run("git", "-C", log, "remote", "add", "origin", remote)
		require.NoError(t, os.WriteFile(filepath.Join(log, fixture.Publication.Unrelated), []byte(fixture.Publication.Staged), 0600))
		run("git", "-C", log, "add", "--", fixture.Publication.Unrelated)
		stub := "#!/bin/sh\nset -eu\ntest \"$1\" = link\ntest \"$3\" = --rev\ntest \"$5\" = --view\ntest \"$6\" = code\ngit cat-file -e \"$4:$2\"\nprintf 'synthetic-blob:%s:%s\\n' \"$4\" \"$2\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "kc"), []byte(stub), 0700))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("work", work)
		var shell []string
		for _, block := range strings.Split(string(doc), "```sh\n")[1:] {
			shell = append(shell, strings.SplitN(block, "```", 2)[0])
		}
		require.Len(t, shell, 6)
		out := run("bash", "-c", shell[4]+"\n"+shell[5])
		rev := run("git", "-C", log, "rev-parse", "HEAD")
		require.Contains(t, out, "synthetic-blob:"+rev+":"+fixture.Publication.Path)
		require.Equal(t, fixture.Publication.Path, run("git", "-C", log, "diff-tree", "--no-commit-id", "--name-only", "-r", rev))
		require.Equal(t, fixture.Publication.Unrelated, run("git", "-C", log, "diff", "--cached", "--name-only"))
		blob, err := exec.Command("git", "--git-dir="+remote, "show", rev+":"+fixture.Publication.Path).Output()
		require.NoError(t, err)
		require.Equal(t, []byte(fixture.Publication.Payload), blob)
		require.Equal(t, rev, run("git", "--git-dir="+remote, "rev-parse", "refs/heads/"+fixture.Publication.Branch))
	})
	t.Run("real-show-parser-and-read-wire", func(t *testing.T) {
		backend, id := store.NewTestAria(t, "exact-export", message.Patch{})
		ir, err := backend.OpenFigIR(id)
		require.NoError(t, err)
		for _, msg := range fixture.Show.Messages {
			_, err := ir.Append(arialog.Entry[message.Message]{Payload: msg})
			require.NoError(t, err)
		}
		_, runtime := serveBackend(t, backend)
		loaded := isolateColdStart(t, runtime)
		turn := strconv.Itoa(fixture.Show.Turn)
		wire := stdoutOf(t, func() {
			runShow(loaded, id, []string{"--from", turn, "--to", turn, "-j"})
		})
		require.True(t, json.Valid([]byte(wire)), wire)
		canonical := stdoutOf(t, func() {
			runShow(loaded, id, []string{"--before", strconv.Itoa(fixture.Show.Turn + 1), "--last", "1", "-j"})
		})
		runExactExportCase(t, scripts[0], exactExportCase{
			Turn: fixture.Show.Turn, Page: json.RawMessage(wire), Confirmation: json.RawMessage(canonical), Want: fixture.Show.Want,
		})
	})
}

func runExactExportCase(t *testing.T, script string, tc exactExportCase) {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	output := filepath.Join(dir, "output")
	payload := []byte(tc.Source)
	args := []string{script, source}
	if tc.Page != nil {
		payload = tc.Page
		confirmation := tc.Confirmation
		if confirmation == nil {
			confirmation = tc.Page
		}
		confirmed := filepath.Join(dir, "confirmation.json")
		require.NoError(t, os.WriteFile(confirmed, confirmation, 0600))
		args = append(args, confirmed, strconv.Itoa(tc.Turn))
	}
	require.NoError(t, os.WriteFile(source, payload, 0600))
	if tc.SamePath {
		output = source
	} else if tc.Existing != nil {
		require.NoError(t, os.WriteFile(output, []byte(*tc.Existing), 0600))
	}
	args = append(args, output)
	if tc.Node != nil {
		args = append(args, strconv.Itoa(*tc.Node))
	}
	printed, err := exec.Command("python3", args...).CombinedOutput()
	if tc.Error {
		require.Error(t, err, string(printed))
		if tc.ErrorText != "" {
			require.Contains(t, string(printed), tc.ErrorText)
		}
		if !tc.SamePath && tc.Existing == nil {
			_, err := os.Stat(output)
			require.ErrorIs(t, err, os.ErrNotExist, "refusal must precede output creation")
		} else if tc.Existing != nil {
			got, err := os.ReadFile(output)
			require.NoError(t, err)
			require.Equal(t, *tc.Existing, string(got))
		}
	} else {
		require.NoError(t, err, string(printed))
		got, err := os.ReadFile(output)
		require.NoError(t, err)
		require.Equal(t, []byte(tc.Want), got)
		require.Equal(t, tc.Counts, string(printed))
	}
	unchanged, err := os.ReadFile(source)
	require.NoError(t, err)
	require.Equal(t, payload, unchanged, "exact source must remain unchanged")
}
