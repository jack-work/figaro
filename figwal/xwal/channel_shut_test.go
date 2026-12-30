package xwal

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// shutChannelStore is a store with one trunk of history, opened anew, whose
// named channel cannot be opened until open is called. Heads are never
// unloaded, so nothing but the next asking can end an error. The segment files
// are closed, not the directory: that of the timeline holds the node's marker.
func shutChannelStore(t *testing.T, channel string, derived ...string) (s *Store, trunk string, open func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	root := t.TempDir()
	opts := testStoreOptions()
	opts.IdleUnload = -1
	opts.Unkeyed = []string{"chalkboard"}
	opts.Opaque = []string{"cache"}
	if len(derived) > 0 {
		opts.Derived = func(name string) bool { return slices.Contains(derived, name) }
	}
	s, err := OpenStore(root, opts)
	require.NoError(t, err)
	trunk, err = s.SpawnUnderRoot()
	require.NoError(t, err)
	for i := range 4 {
		lt, err := s.Append(trunk, "ir", 0, fmt.Appendf(nil, `{"n":%d}`, i), nil)
		require.NoError(t, err)
		_, err = s.Append(trunk, "chalkboard", 0, fmt.Appendf(nil, `{"k%d":"v"}`, i), nil)
		require.NoError(t, err)
		_, err = s.Append(trunk, "cache", lt, fmt.Appendf(nil, `{"c":%d}`, i), nil)
		require.NoError(t, err)
	}
	_, err = s.Append(trunk, "cache", 0, []byte(`{"c":"ahead"}`), nil)
	require.NoError(t, err)
	head, ok := s.HeadNode(trunk)
	require.True(t, ok)
	require.NoError(t, s.Close())

	s, err = OpenStore(root, opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	segs, err := filepath.Glob(filepath.Join(root, channel, fsName(head), "*.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, segs)
	mode := func(m os.FileMode) {
		for _, seg := range segs {
			require.NoError(t, os.Chmod(seg, m))
		}
	}
	mode(0)
	return s, trunk, func() { mode(0o644) }
}

func TestAChannelThatFailedToOpenIsAskedAgain(t *testing.T) {
	s, trunk, open := shutChannelStore(t, "chalkboard")
	x, err := s.Head(trunk)
	require.NoError(t, err)
	defer x.Close()
	require.ErrorIs(t, x.OpenChannel("chalkboard"), os.ErrPermission)
	open()
	require.NoError(t, x.OpenChannel("chalkboard"))
	_, last, err := x.ChannelBounds("chalkboard")
	require.NoError(t, err)
	require.NotZero(t, last)
}

func TestAForkIsRefusedWhileItsParentCannotBeRead(t *testing.T) {
	for name, tc := range map[string]struct {
		channel string
		at      uint64
		derived []string
	}{
		"the timeline, at the tail":    {channel: "ir"},
		"the timeline, at a record":    {channel: "ir", at: 3},
		"another channel, at the tail": {channel: "chalkboard"},
		"another channel, at a record": {channel: "chalkboard", at: 3},
		"a log nobody called derived":  {channel: "cache"},
		"a log beside a derived one":   {channel: "cache", derived: []string{"other"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, trunk, open := shutChannelStore(t, tc.channel, tc.derived...)
			before := len(s.ListLight())
			_, err := s.ForkAt(trunk, tc.at)
			require.ErrorIs(t, err, os.ErrPermission)
			require.Len(t, s.ListLight(), before, "a refused fork was born")

			open()
			child, err := s.ForkAt(trunk, tc.at)
			require.NoError(t, err)
			want := lastOf(t, s, trunk)
			if tc.at != 0 {
				require.Equal(t, tc.at, lastOf(t, s, child)["ir"])
				require.NotZero(t, lastOf(t, s, child)["chalkboard"])
				return
			}
			want["cache"]-- // its last record belongs to the next one of the timeline
			require.Equal(t, want, lastOf(t, s, child))
		})
	}
}

// A derived log is drawn again from the timeline, so its damage must not keep
// anyone from being born.
func TestAForkIsBornWithoutACacheThatCannotBeRead(t *testing.T) {
	for name, at := range map[string]uint64{"at the tail": 0, "at a record": 3} {
		t.Run(name, func(t *testing.T) {
			s, trunk, open := shutChannelStore(t, "cache", "cache")
			child, err := s.ForkAt(trunk, at)
			require.NoError(t, err)
			open()
			parent, got := lastOf(t, s, trunk), lastOf(t, s, child)
			require.NotZero(t, parent["cache"])
			require.Zero(t, got["cache"], "the child took a place in a cache nobody could read")
			require.NotZero(t, got["chalkboard"])
			if at != 0 {
				require.Equal(t, at, got["ir"])
				return
			}
			require.Equal(t, parent["ir"], got["ir"])
			require.Equal(t, parent["chalkboard"], got["chalkboard"])
		})
	}
}

func lastOf(t *testing.T, s *Store, trunk string) map[string]uint64 {
	t.Helper()
	infos, err := s.Channels(trunk)
	require.NoError(t, err)
	out := map[string]uint64{}
	for _, c := range infos {
		require.NoError(t, c.Err)
		out[c.Name] = c.Last
	}
	return out
}
