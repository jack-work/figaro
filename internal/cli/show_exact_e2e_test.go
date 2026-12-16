package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
	"github.com/stretchr/testify/require"
)

type streamedBlock struct {
	Type   string   `json:"type"`
	Chunks []string `json:"chunks"`
}

func sseEvent(w io.Writer, kind, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func quoteJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func streamBlocks(w http.ResponseWriter, blocks []streamedBlock) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	sseEvent(w, "message_start", `{"type":"message_start","message":{"usage":{"input_tokens":5}}}`)
	for i, b := range blocks {
		switch b.Type {
		case "thinking":
			sseEvent(w, "content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"thinking","thinking":""}}`, i))
			for _, c := range b.Chunks {
				sseEvent(w, "content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"thinking_delta","thinking":%s}}`, i, quoteJSON(c)))
			}
			sseEvent(w, "content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"signature_delta","signature":"synthetic"}}`, i))
		default:
			sseEvent(w, "content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text"}}`, i))
			for _, c := range b.Chunks {
				sseEvent(w, "content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%s}}`, i, quoteJSON(c)))
			}
		}
		sseEvent(w, "content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
	}
	sseEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)
	sseEvent(w, "message_stop", `{"type":"message_stop"}`)
}

// A real streamed reply, through a scratch daemon: its prose node has one
// source record, so --exact prints the stored bytes rather than refusing.
func TestShowExactOverARealStreamedReply(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a daemon; skipped under -short")
	}
	var fixture struct {
		Streamed []struct {
			Name   string          `json:"name"`
			Blocks []streamedBlock `json:"blocks"`
			Want   string          `json:"want"`
		} `json:"streamed"`
	}
	raw := loadShowExactRaw(t)
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Streamed)

	var current []streamedBlock
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/messages") {
			http.NotFound(w, r)
			return
		}
		_, _ = io.ReadAll(r.Body)
		streamBlocks(w, current)
	}))
	t.Cleanup(srv.Close)
	rig := newSendRig(t, srv.URL)
	t.Cleanup(func() { _ = rig.cmd("stop").Run() })

	for _, tc := range fixture.Streamed {
		t.Run(tc.Name, func(t *testing.T) {
			current = tc.Blocks
			id := freshAria(t, rig)
			out, err := rig.cmd("send", "--id", id, "--", "go").CombinedOutput()
			require.NoError(t, err, "send: %s", out)

			wire, err := rig.cmd("show", id, "-a", "-j").Output()
			require.NoError(t, err)
			var page aria.Page
			require.NoError(t, json.Unmarshal(wire, &page))
			require.NotEmpty(t, page.Parts)
			turn := page.Parts[len(page.Parts)-1]
			prose, thinking, wantThinking := 0, 0, 0
			for _, b := range tc.Blocks {
				if b.Type == "thinking" {
					wantThinking++
				}
			}
			for _, n := range turn.Nodes {
				if n.Type == livedoc.NodeThinking {
					thinking++
				}
				if isReplyProse(n) {
					prose++
					require.Len(t, n.Src, 1, "a streamed prose node carries one source record")
					require.Equal(t, strings.TrimRight(tc.Want, "\n"), n.Markdown, "the read serves the trimmed text")
				}
			}
			require.Equal(t, 1, prose)
			require.Equal(t, wantThinking, thinking)

			got, err := rig.cmd("show", fmt.Sprintf("%s:%d", id, turn.ID), "--exact").Output()
			require.NoError(t, err)
			require.Equal(t, tc.Want, string(got))
		})
	}
}
