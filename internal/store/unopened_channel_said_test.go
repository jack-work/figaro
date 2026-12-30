package store

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAReaderHearsThatAChannelCouldNotBeOpened(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	const idle = 5 * time.Millisecond
	before := HandleIdleForTest()
	SetHandleIdle(idle)
	t.Cleanup(func() { SetHandleIdle(before) })
	root := t.TempDir()
	be, err := NewXwalBackend(root, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = be.Close() })
	id := mustNewAriaTB(t, be)
	log, err := be.OpenFigIR(id)
	require.NoError(t, err)
	writeFigIR(t, log, "kept")
	node, ok := be.store.trunks.HeadNode(id)
	require.True(t, ok)
	x, err := be.store.openNode(id)
	require.NoError(t, err)
	_, last, err := x.ChannelBounds(chanIR)
	require.NoError(t, err)
	require.NotZero(t, last)
	_, last, err = x.ChannelBounds("a channel it does not have")
	require.NoError(t, err)
	require.Zero(t, last)
	x.Close()

	var said bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&said, nil)))
	defer slog.SetDefault(old)
	dir := filepath.Join(root, chanIR, node)
	require.NoError(t, os.Chmod(dir, 0))
	defer func() { _ = os.Chmod(dir, 0o755) }()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		be.EvictIdle(nil, -time.Hour)
		time.Sleep(20 * idle)
		if raw := be.OpenNode(id); raw != nil && raw.Len() == 0 {
			break
		}
	}
	require.Contains(t, said.String(), "a channel cannot be opened")
	require.Equal(t, 1, strings.Count(said.String(), "a channel cannot be opened"), "said once a minute")
}
