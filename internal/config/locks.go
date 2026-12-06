package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type LayerLock struct{ Name, Path string }

func (l *Loaded) Locks() ([]LayerLock, error) {
	var out []LayerLock
	for _, d := range l.Layers() {
		if !l.IsBase(d) {
			continue
		}
		for _, name := range []string{".locked", "outfits/.locked"} {
			p := filepath.Join(d, name)
			data, err := os.ReadFile(p)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
				if line == "" {
					continue
				}
				if !strings.Contains(line, ":") {
					line = "outfit:" + line
				}
				out = append(out, LayerLock{line, p})
			}
		}
	}
	return out, nil
}

func (l *Loaded) RefuseLocked(target string) error {
	locks, err := l.Locks()
	if err != nil {
		return err
	}
	for _, lock := range locks {
		matches := lock.Name == target
		if strings.HasPrefix(lock.Name, "table:") && strings.HasPrefix(target, "key:") {
			table := strings.TrimPrefix(lock.Name, "table:")
			key := strings.TrimPrefix(target, "key:")
			matches = key == table || strings.HasPrefix(key, table+".")
		}
		if lock.Name == "file:policy.toml" && target == "key:authz.policy" {
			matches = true
		}
		if matches {
			return fmt.Errorf("%s is locked by %s; change it in the source of that base", target, lock.Path)
		}
	}
	return nil
}

func (l *Loaded) validateLocks() error {
	if l.ReadOnly {
		return nil
	}
	locks, err := l.Locks()
	if err != nil {
		return err
	}
	overlay, err := readTOMLMap(filepath.Join(l.ConfigDir, "config.toml"))
	if err != nil {
		return err
	}
	var keys map[string]string = map[string]string{}
	mergeTOML(map[string]any{}, overlay, "", "overlay", keys)
	for _, lock := range locks {
		kind, name, ok := strings.Cut(lock.Name, ":")
		if !ok {
			continue
		}
		switch kind {
		case "file":
			if _, err := os.Stat(filepath.Join(l.ConfigDir, name)); err == nil {
				return fmt.Errorf("%s in the overlay overrides a lock in %s; remove it", name, lock.Path)
			}
		case "provider":
			if _, err := os.Stat(l.ProviderAuthPath(name)); err == nil {
				return fmt.Errorf("provider %s in the overlay overrides a lock in %s; remove it", name, lock.Path)
			}
		case "key", "table":
			for key := range keys {
				if key == name || kind == "table" && strings.HasPrefix(key, name+".") {
					return fmt.Errorf("%s in the overlay overrides a lock in %s; remove it", key, lock.Path)
				}
			}
		}
		if lock.Name == "file:policy.toml" {
			if _, ok := keys["authz.policy"]; ok {
				return fmt.Errorf("authz.policy in the overlay overrides a policy lock in %s", lock.Path)
			}
		}
	}
	return nil
}
