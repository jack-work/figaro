package xwal

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/jack-work/figaro/figwal/disk"
)

type StampedOwnLog struct {
	Node     string `json:"node"`
	Channel  string `json:"channel"`
	Base     uint64 `json:"base"`
	Recorded uint64 `json:"recorded"`
	Segments int    `json:"segments"`
	Fixed    bool   `json:"fixed"`
}

func StampedOwnLogs(root string, apply bool) ([]StampedOwnLog, error) {
	layout, err := ReadLayout(root)
	if err != nil {
		return nil, err
	}
	lock, err := lockRoot(root)
	if err != nil {
		return nil, err
	}
	defer unlockRoot(lock)
	man, err := readManifestFile(root)
	if err != nil {
		return nil, err
	}
	codec, err := codecByName(man.Codec)
	if err != nil {
		return nil, err
	}
	var out []StampedOwnLog
	for _, key := range slices.Sorted(maps.Keys(layout.Nodes)) {
		irDir := filepath.Join(root, layout.Main, fsName(key))
		m, _, err := readNodeMarker(irDir)
		if err != nil {
			return out, err
		}
		for _, ch := range layout.Channels {
			dir := filepath.Join(root, ch, fsName(key))
			if ch == layout.Main {
				dir = irDir
			}
			if _, err := os.Stat(filepath.Join(dir, ".fork")); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return out, err
			}
			base, err := disk.ForkBaseOf(dir)
			if err != nil || base <= 1 {
				continue
			}
			segs, err := segmentBases(dir, codec)
			if err != nil {
				return out, err
			}
			if len(segs) == 0 || segs[0] != 1 {
				continue
			}
			s := StampedOwnLog{Node: key, Channel: ch, Base: base, Recorded: m.bases[ch], Segments: len(segs)}
			if apply {
				if err := writeForkMarker(dir, 1); err != nil {
					return out, err
				}
				s.Fixed = true
			}
			out = append(out, s)
		}
	}
	return out, nil
}
