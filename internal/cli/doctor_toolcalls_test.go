package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/store/storetest"
)

// A history that cannot be read has not been checked. Doctor must name it,
// and must not close with the sentence that every figaro is whole.
func TestDoctorNamesAHistoryItCouldNotCheck(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	offlineDoctorFixture(t)
	root := boot.AriaRoot()
	whole, shut := storetest.Conversation(t, root, 2), storetest.Conversation(t, root, 2)
	check := func() (out, errs string) {
		t.Helper()
		var o, e bytes.Buffer
		prevOut, prevErr := stdout, stderrw
		stdout, stderrw = &o, &e
		defer func() { stdout, stderrw = prevOut, prevErr }()
		require.NoError(t, runDoctorToolCalls(true))
		return o.String(), e.String()
	}
	const allWhole = "no aria carries an unanswered tool call"
	out, errs := check()
	require.Contains(t, out, allWhole, "control: both can be read")
	require.Empty(t, errs)

	markers, err := filepath.Glob(filepath.Join(root, "ir", "*", ".node"))
	require.NoError(t, err)
	at := slices.IndexFunc(markers, func(m string) bool {
		raw, err := os.ReadFile(m)
		return err == nil && slices.Contains(strings.Split(string(raw), "\n"), "trunk="+shut)
	})
	require.GreaterOrEqual(t, at, 0)
	segments, err := filepath.Glob(filepath.Join(filepath.Dir(markers[at]), "*.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, segments)
	for _, s := range segments {
		require.NoError(t, os.Chmod(s, 0))
		t.Cleanup(func() { _ = os.Chmod(s, 0o644) })
	}

	out, errs = check()
	require.NotContains(t, out, allWhole)
	require.Contains(t, out, "1 aria(s) could not be read")
	require.Contains(t, errs, shut)
	require.NotContains(t, errs, whole)
}
