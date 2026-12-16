package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/sdk/aria"
	"github.com/stretchr/testify/require"
)

type showExactFixture struct {
	Refuse []struct {
		Name  string   `json:"name"`
		Argv  []string `json:"argv"`
		Error string   `json:"error"`
	} `json:"refuse"`
	Target []struct {
		Name string `json:"name"`
		Spec string `json:"spec"`
		Want struct {
			ID      string `json:"id"`
			Turn    uint64 `json:"turn"`
			Block   int    `json:"block"`
			ByBlock bool   `json:"by_block"`
		} `json:"want"`
	} `json:"target"`
	Select []struct {
		Name   string `json:"name"`
		Spec   string `json:"spec"`
		Logged bool   `json:"logged"`
		Pages  []struct {
			At   aria.Anchor `json:"at"`
			Page aria.Page   `json:"page"`
		} `json:"pages"`
		IR    map[uint64][]message.Content `json:"ir"`
		Want  string                       `json:"want"`
		Error string                       `json:"error"`
	} `json:"select"`
	Served []struct {
		Name       string            `json:"name"`
		Blocks     []showPagingBlock `json:"blocks"`
		SpecTurn   string            `json:"spec_turn"`
		WantBlock  int               `json:"want_block"`
		Want       *string           `json:"want"`
		WriteFails bool              `json:"write_fails"`
		Error      string            `json:"error"`
	} `json:"served"`
}

func loadShowExactRaw(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/show_exact.json")
	require.NoError(t, err)
	return raw
}

func loadShowExact(t *testing.T) showExactFixture {
	t.Helper()
	var f showExactFixture
	require.NoError(t, json.Unmarshal(loadShowExactRaw(t), &f))
	return f
}

func TestShowExactRefusesBeforeAnyRead(t *testing.T) {
	for _, tc := range loadShowExact(t).Refuse {
		t.Run(tc.Name, func(t *testing.T) {
			r := buildRouter("figaro", nil)
			var out, errw strings.Builder
			r.Stdout, r.Stderr = &out, &errw
			var stdoutBuf bytes.Buffer
			prev := stdout
			stdout = &stdoutBuf
			defer func() { stdout = prev }()
			stderr := stderrOf(t)
			code, exited := captureExit(t, func() { r.Run(tc.Argv) })
			require.True(t, exited, "a refusal exits")
			require.Equal(t, 2, code)
			require.Empty(t, stdoutBuf.String())
			require.Empty(t, out.String())
			require.Contains(t, stderr.String(), tc.Error)
		})
	}
}

func TestShowExactTargetParsesTurnAndBlock(t *testing.T) {
	for _, tc := range loadShowExact(t).Target {
		t.Run(tc.Name, func(t *testing.T) {
			got, err := parseExactTarget(tc.Spec, nil)
			require.NoError(t, err)
			require.Equal(t, exactTarget{id: tc.Want.ID, turn: tc.Want.Turn, block: tc.Want.Block, byBlock: tc.Want.ByBlock}, got)
		})
	}
}

func TestShowExactSelectsOneWholeProseBlock(t *testing.T) {
	for _, tc := range loadShowExact(t).Select {
		t.Run(tc.Name, func(t *testing.T) {
			read := func(_ context.Context, req rpc.ReadRequest) (aria.Page, error) {
				for _, p := range tc.Pages {
					if !req.Backward && p.At == req.At {
						return p.Page, nil
					}
				}
				t.Fatalf("unscripted read: backward=%v at=%+v", req.Backward, req.At)
				return aria.Page{}, nil
			}
			target, err := parseExactTarget(tc.Spec, nil)
			require.NoError(t, err)
			ir := func(_ context.Context, _ string, lt uint64) (message.Message, error) {
				content, ok := tc.IR[lt]
				if !ok {
					return message.Message{}, fmt.Errorf("the log holds no record at LT %d", lt)
				}
				return message.Message{Role: message.RoleOutput, Content: content}, nil
			}
			got, err := exactText(context.Background(), read, ir, "s", target, tc.Logged)
			if tc.Error != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.Error)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.Want, got)
		})
	}
}

func TestShowExactOverAServedStore(t *testing.T) {
	for _, tc := range loadShowExact(t).Served {
		t.Run(tc.Name, func(t *testing.T) {
			backend, id := store.NewTestAria(t, "show-exact", message.Patch{})
			ir, err := backend.OpenFigIR(id)
			require.NoError(t, err)
			var content []message.Content
			for _, b := range tc.Blocks {
				content = append(content, message.Content{Type: message.ContentType(b.Type), Text: b.body()})
			}
			for _, m := range []message.Message{
				{Role: message.RoleInput, TurnID: 7, Content: []message.Content{message.TextContent("question")}},
				{Role: message.RoleOutput, TurnID: 7, Content: content},
				{Role: message.RoleInput, TurnID: 8, Content: []message.Content{message.TextContent("sealing question")}},
			} {
				_, err := ir.Append(arialog.Entry[message.Message]{Payload: m})
				require.NoError(t, err)
			}
			_, runtime := serveBackend(t, backend)
			loaded := isolateColdStart(t, runtime)
			spec := id + ":" + tc.SpecTurn
			if tc.Error != "" {
				var out bytes.Buffer
				prev := stdout
				stdout = &out
				if tc.WriteFails {
					stdout = failingWriter{}
				}
				defer func() { stdout = prev }()
				stderr := stderrOf(t)
				code, exited := captureExit(t, func() { runShowExact(loaded, spec, nil) })
				require.True(t, exited)
				require.Equal(t, 1, code)
				require.Empty(t, out.String())
				require.Contains(t, stderr.String(), tc.Error)
				if !tc.WriteFails {
					require.Contains(t, stderr.String(), "nothing printed")
				}
				return
			}
			got := stdoutOf(t, func() { runShowExact(loaded, spec, nil) })
			want := tc.Blocks[tc.WantBlock].body()
			if tc.Want != nil {
				want = *tc.Want
			}
			require.Equal(t, want, got)
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("synthetic write failure") }
