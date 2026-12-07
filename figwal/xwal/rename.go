package xwal

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jack-work/figaro/figwal/disk"
)

func RenameChannel(root, from, to string) error {
	if err := validChannelName(from); err != nil {
		return fmt.Errorf("xwal: rename channel: from: %w", err)
	}
	if err := validChannelName(to); err != nil {
		return fmt.Errorf("xwal: rename channel: to: %w", err)
	}
	if from == to {
		return nil
	}
	m, err := readManifestFile(root)
	if err != nil {
		return err
	}
	var found bool
	for _, c := range m.Channels {
		switch c.Name {
		case from:
			found = true
		case to:
			if !found {
				return nil
			}
			return fmt.Errorf("xwal: rename channel %q -> %q: both exist", from, to)
		}
	}
	if !found {
		return fmt.Errorf("xwal: rename channel %q: no such channel", from)
	}

	src, dst := filepath.Join(root, filepath.FromSlash(from)), filepath.Join(root, filepath.FromSlash(to))
	if _, err := os.Stat(src); err == nil {
		if _, err := os.Stat(dst); err == nil {
			return fmt.Errorf("xwal: rename channel %q -> %q: %s already exists", from, to, dst)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.Rename(src, dst); err != nil {
			return fmt.Errorf("xwal: rename channel dir: %w", err)
		}
		if err := disk.SyncDir(filepath.Dir(dst)); err != nil {
			return err
		}
		if err := disk.SyncDir(filepath.Dir(src)); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	for i := range m.Channels {
		if m.Channels[i].Name != from {
			continue
		}
		if m.Channels[i].Reducer == from {
			m.Channels[i].Reducer = to
		}
		m.Channels[i].Name = to
	}
	if m.Main == from {
		m.Main = to
	}
	return writeManifest(root, m)
}

func validChannelName(name string) error {
	native := filepath.FromSlash(name)
	if name == "" || filepath.IsAbs(native) || filepath.Clean(native) != native ||
		native == "." || native == ".." || strings.HasPrefix(native, ".."+string(filepath.Separator)) {
		return fmt.Errorf("invalid channel name %q", name)
	}
	for _, component := range strings.FieldsFunc(native, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.HasPrefix(component, ".") || component == manifestName {
			return fmt.Errorf("reserved channel path component %q", component)
		}
	}
	return nil
}
