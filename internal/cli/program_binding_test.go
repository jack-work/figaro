package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func programRecorder(t *testing.T) (program, out string) {
	t.Helper()
	dir := t.TempDir()
	out = filepath.Join(dir, "seen")
	program = filepath.Join(dir, "finder")
	script := "#!/bin/sh\nprintf '%s\\n' \"env=$FIGARO_SELECTION\" \"$@\" > " + out + ".part\nmv " + out + ".part " + out + "\n"
	require.NoError(t, os.WriteFile(program, []byte(script), 0o755))
	return program, out
}

func bindInVisual(t *testing.T, keys, action string) {
	t.Helper()
	layers := append([]keyLayer{{name: userLayerName, modes: inEverywhere, binds: []keyBind{bind(keys, action)}}}, defaultLayers...)
	rows, diags := compileLayers(layers)
	require.Empty(t, diags)
	prevRows, prevLayers := liveRows, liveLayers
	liveRows, liveLayers = rows, layers
	buildKeyIndex()
	t.Cleanup(func() {
		liveRows, liveLayers = prevRows, prevLayers
		buildKeyIndex()
	})
}

// Any key runs any program on the word under the cursor, by the path Ctrl+Enter
// takes to the editor.
func TestAKeyRunsAProgramOnTheWordUnderTheCursor(t *testing.T) {
	t.Setenv("FIGARO_STATE_DIR", t.TempDir())
	program, out := programRecorder(t)
	plainEditorRunner(t)
	bindInVisual(t, "M-l", "!"+program+" -c {}")

	in, tc, done := editorInput(t, t.TempDir(), "")
	in.mu.Lock()
	in.lt.tr.runProgram = in.runProgram
	in.lt.tr.key('v')
	in.lt.tr.key('w')
	word := in.lt.tr.visualTextUnderCursor()
	in.mu.Unlock()
	require.NotEmpty(t, word)
	tc.send([]byte("\x1bl"))
	require.Equal(t, []string{"env=" + word, "-c", word}, waitArgv(t, out))
	tc.send([]byte{0x04})
	waitSignal(t, done, "input loop exit")
}

// The text comes from a model: it stays one argument and no shell reads it.
func TestAProgramGetsTheTextAsOneArgument(t *testing.T) {
	text := `$(touch x); 'a' | b "c" {}`
	require.Equal(t, []string{"nvim", "-c", "LogFind", text}, programArgv("nvim -c LogFind {}", text))
}

func TestAProgramThatIsNotThereIsNamed(t *testing.T) {
	t.Setenv("FIGARO_STATE_DIR", t.TempDir())
	plainEditorRunner(t)
	in, tc, done := editorInput(t, t.TempDir(), "")
	in.runProgram("no-such-finder {}", "two\nlines")
	require.Eventually(t, func() bool {
		in.mu.Lock()
		defer in.mu.Unlock()
		for _, n := range in.lt.tr.notes.newestFirst() {
			if strings.HasPrefix(n.text, "no-such-finder: ") {
				return true
			}
		}
		return false
	}, 3*time.Second, 10*time.Millisecond)
	tc.send([]byte{0x04})
	waitSignal(t, done, "input loop exit")
}

func TestAProgramBindingThatCannotRunIsRefused(t *testing.T) {
	visual := &keyLayer{name: "visual", modes: inVisual}
	panels := &keyLayer{name: "panels", modes: inPanel}
	require.Empty(t, refuseUserBind(visual, "M-l", "!nvim -c LogFind"))
	require.Contains(t, refuseUserBind(visual, "M-l", "! "), "names a program")
	require.Contains(t, refuseUserBind(panels, "M-l", "!nvim"), "only in visual mode")
	require.Equal(t, "runs nvim -c LogFind on the text under the cursor", actionSummary("!nvim -c LogFind", modeVisual, true))
}
