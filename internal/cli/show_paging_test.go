package cli

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/sdk/aria"
	"github.com/stretchr/testify/require"
)

type showPagingBlock struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Repeat int    `json:"repeat"`
	Count  int    `json:"count"`
}

func (b showPagingBlock) body() string {
	return strings.Repeat(b.Text, max(b.Repeat, 1))
}

type showPagingPart struct {
	Turn        uint64   `json:"turn"`
	From        uint64   `json:"from"`
	ClippedHead bool     `json:"clipped_head"`
	ClippedTail bool     `json:"clipped_tail"`
	Nodes       int      `json:"nodes"`
	Markdown    []string `json:"markdown"`
}

type showPagingFixture struct {
	Show []struct {
		Name  string `json:"name"`
		Turns []struct {
			Turn   uint64            `json:"turn"`
			Blocks []showPagingBlock `json:"blocks"`
		} `json:"turns"`
		FormBytes  int              `json:"form_bytes"`
		LastIsTail bool             `json:"last_is_tail"`
		Args       []string         `json:"args"`
		Want       []showPagingPart `json:"want"`
		Pages      int              `json:"pages"`
		WireBytes  int              `json:"wire_bytes"`
		MoreBefore bool             `json:"more_before"`
		Notice     string           `json:"notice"`
	} `json:"show"`
	Gather []struct {
		Name  string   `json:"name"`
		Args  []string `json:"args"`
		Pages []struct {
			Backward bool        `json:"backward"`
			At       aria.Anchor `json:"at"`
			Page     aria.Page   `json:"page"`
		} `json:"pages"`
		Want   []showPagingPart `json:"want"`
		Error  string           `json:"error"`
		JSON   []showPagingPart `json:"json"`
		Notice string           `json:"notice"`
	} `json:"gather"`
}

func loadShowPaging(t *testing.T) showPagingFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/show_paging.json")
	require.NoError(t, err)
	var f showPagingFixture
	require.NoError(t, json.Unmarshal(raw, &f))
	for _, row := range f.Show {
		for i, turn := range row.Turns {
			var blocks []showPagingBlock
			for _, b := range turn.Blocks {
				blocks = append(blocks, slices.Repeat([]showPagingBlock{b}, max(b.Count, 1))...)
			}
			row.Turns[i].Blocks = blocks
		}
	}
	return f
}

func pagingSummary(parts []aria.TurnPart, withMarkdown bool) []showPagingPart {
	out := make([]showPagingPart, 0, len(parts))
	for _, p := range parts {
		s := showPagingPart{Turn: p.ID, From: p.From, ClippedHead: p.ClippedHead, ClippedTail: p.ClippedTail}
		if withMarkdown {
			for _, n := range p.Nodes {
				s.Markdown = append(s.Markdown, n.Markdown)
			}
		} else {
			s.Nodes = len(p.Nodes)
		}
		out = append(out, s)
	}
	return out
}

// show -j over a real served store: every selected turn arrives whole, in
// source order, however many 512 KiB pages it spans. A row with pages also
// counts what the read cost: a turn that began a 520 KB study came one message
// a page, each with the whole study again (#390).
func TestShowJSONReturnsWholeTurnsAcrossPages(t *testing.T) {
	for _, tc := range loadShowPaging(t).Show {
		t.Run(tc.Name, func(t *testing.T) {
			backend, id := store.NewTestAria(t, "show-paging", message.Patch{})
			ir, err := backend.OpenFigIR(id)
			require.NoError(t, err)
			if tc.FormBytes > 0 {
				_, err := backend.ApplyForm(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{
					"brief": json.RawMessage(`"` + strings.Repeat("b", tc.FormBytes) + `"`)}, nil))
				require.NoError(t, err)
			}
			source := map[uint64][]showPagingBlock{}
			var last uint64
			for _, turn := range tc.Turns {
				var content []message.Content
				for _, b := range turn.Blocks {
					content = append(content, message.Content{Type: message.ContentType(b.Type), Text: b.body()})
				}
				source[turn.Turn] = turn.Blocks
				last = turn.Turn
				for _, m := range []message.Message{
					{Role: message.RoleInput, TurnID: turn.Turn, Content: []message.Content{message.TextContent("question")}},
					{Role: message.RoleOutput, TurnID: turn.Turn, Content: content},
				} {
					_, err := ir.Append(arialog.Entry[message.Message]{Payload: m})
					require.NoError(t, err)
				}
			}
			if !tc.LastIsTail {
				_, err = ir.Append(arialog.Entry[message.Message]{Payload: message.Message{
					Role: message.RoleInput, TurnID: last + 1, Content: []message.Content{message.TextContent("sealing question")},
				}})
				require.NoError(t, err)
			}
			acli, runtime := serveBackend(t, backend)
			loaded := isolateColdStart(t, runtime)

			notice := stderrOf(t)
			wire := stdoutOf(t, func() { runShow(loaded, id, tc.Args) })
			var page aria.Page
			require.NoError(t, json.Unmarshal([]byte(wire), &page))

			require.Equal(t, tc.Want, pagingSummary(page.Parts, false))
			for _, p := range page.Parts {
				blocks := source[p.ID]
				for i, n := range p.Nodes {
					b := blocks[int(p.From)+i]
					require.Equal(t, livedoc.NodeType(b.Type), n.Type, "turn %d node %d", p.ID, int(p.From)+i)
					require.Equal(t, b.body(), n.Markdown, "turn %d node %d", p.ID, int(p.From)+i)
				}
			}
			if tc.MoreBefore {
				require.True(t, page.More.Before, "a dropped head must show as more before")
			}
			if tc.Notice != "" {
				require.Contains(t, notice.String(), tc.Notice)
			}
			if tc.Pages == 0 {
				return
			}
			pages, wireBytes := 0, 0
			_, err = gatherShowTurns(context.Background(), func(ctx context.Context, req rpc.ReadRequest) (aria.Page, error) {
				p, err := acli.Read(ctx, req)
				require.NoError(t, err)
				raw, err := json.Marshal(p)
				require.NoError(t, err)
				pages++
				wireBytes += len(raw)
				held := 0
				for _, part := range p.Parts {
					for _, d := range part.FormDeltas {
						held += len(d.Value)
					}
				}
				require.GreaterOrEqual(t, held, tc.FormBytes, "page %d came without the form changes of its turn", pages)
				return p, nil
			}, id, parseShowArgs(tc.Args))
			require.NoError(t, err)
			require.Equal(t, tc.Pages, pages, "pages read, %d bytes in all", wireBytes)
			require.LessOrEqual(t, wireBytes, tc.WireBytes)
		})
	}
}

// The reader against scripted pages: how it joins a turn cut by the budget,
// and what it refuses when the pages cannot be trusted.
func TestGatherShowTurnsOverScriptedPages(t *testing.T) {
	for _, tc := range loadShowPaging(t).Gather {
		t.Run(tc.Name, func(t *testing.T) {
			read := func(_ context.Context, req rpc.ReadRequest) (aria.Page, error) {
				for _, p := range tc.Pages {
					if p.Backward == req.Backward && p.At == req.At {
						return p.Page, nil
					}
				}
				t.Fatalf("unscripted read: backward=%v at=%+v", req.Backward, req.At)
				return aria.Page{}, nil
			}
			w, err := gatherShowTurns(context.Background(), read, "scripted", parseShowArgs(tc.Args))
			if tc.Error != "" {
				require.ErrorContains(t, err, tc.Error)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.Want, pagingSummary(w.turns, true))
			if tc.JSON != nil {
				wire := stdoutOf(t, func() {
					printShowTurns(&config.Loaded{}, "scripted", form.Snapshot{}, w, parseShowArgs(append(tc.Args, "-j")))
				})
				var page aria.Page
				require.NoError(t, json.Unmarshal([]byte(wire), &page))
				require.Equal(t, tc.JSON, pagingSummary(page.Parts, true))
			}
			if tc.Notice != "" {
				notice := stderrOf(t)
				stdoutOf(t, func() {
					printShowTurns(&config.Loaded{}, "scripted", form.Snapshot{}, w, parseShowArgs(tc.Args))
				})
				require.Contains(t, notice.String(), tc.Notice)
			}
		})
	}
}

// The text view cannot carry clip flags, so a partial turn says so on stderr.
func TestNotePartialTurnsNamesEveryClippedTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		parts []aria.TurnPart
		want  []string
	}{
		{"whole", []aria.TurnPart{{Turn: aria.Turn{ID: 7}}}, nil},
		{"tail", []aria.TurnPart{{Turn: aria.Turn{ID: 7, Nodes: make([]livedoc.Node, 2)}, ClippedTail: true}},
			[]string{"show: turn 7 is partial: read 2 node(s) from node 0"}},
		{"head", []aria.TurnPart{{Turn: aria.Turn{ID: 8, Nodes: make([]livedoc.Node, 1)}, From: 3, ClippedHead: true}},
			[]string{"show: turn 8 is partial: read 1 node(s) from node 3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := stderrOf(t)
			notePartialTurns(tc.parts)
			var got []string
			if s := strings.TrimSpace(buf.String()); s != "" {
				got = strings.Split(s, "\n")
			}
			require.Equal(t, tc.want, got)
		})
	}
}
