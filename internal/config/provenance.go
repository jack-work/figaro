package config

import (
	"path/filepath"
	"sort"
	"strings"
)

type KeyOrigin struct {
	Key       string `json:"key"`
	File      string `json:"file"`
	Layer     string `json:"layer"`
	BaseOwned bool   `json:"base_owned"`
	StartOnly bool   `json:"start_only"`
}

type Shadow struct {
	Name   string   `json:"name"`
	Wins   string   `json:"wins"`
	Hidden []string `json:"hidden"`
}

func (l *Loaded) LayerOf(file string) string {
	if l == nil {
		return ""
	}
	dir := filepath.Dir(file)
	for _, b := range l.Bases {
		profiles := filepath.Join(b, "profiles") + string(filepath.Separator)
		if strings.HasPrefix(dir+string(filepath.Separator), profiles) {
			return "profile"
		}
	}
	if l.IsBase(dir) {
		return "base"
	}
	return "overlay"
}

func IsStartOnly(key string) bool {
	for _, k := range startOnlyKeys {
		if key == k.name || strings.HasPrefix(key, k.name+".") {
			return true
		}
	}
	return false
}

func (l *Loaded) KeyOrigins() []KeyOrigin {
	if l == nil {
		return nil
	}
	out := make([]KeyOrigin, 0, len(l.origin))
	for key, file := range l.origin {
		out = append(out, KeyOrigin{
			Key:       key,
			File:      file,
			Layer:     l.LayerOf(file),
			BaseOwned: l.IsBase(filepath.Dir(file)),
			StartOnly: IsStartOnly(key),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func (l *Loaded) Shadows() []Shadow {
	if l == nil {
		return nil
	}
	names := []string{"keys.toml", "credo.md", "policy.toml"}
	seen := map[string]bool{"keys.toml": true, "credo.md": true, "policy.toml": true}
	if p := l.cfg().Authz.Policy; p != "" && !filepath.IsAbs(p) && !seen[p] {
		seen[p] = true
		names = append(names, p)
	}
	for _, d := range l.Layers() {
		matches, _ := filepath.Glob(filepath.Join(d, "troupes", "*.toml"))
		for _, m := range matches {
			n := filepath.Join("troupes", filepath.Base(m))
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	var out []Shadow
	for _, n := range names {
		files := l.layerFiles(n)
		if len(files) < 2 {
			continue
		}
		out = append(out, Shadow{Name: n, Wins: files[len(files)-1], Hidden: files[:len(files)-1]})
	}
	return out
}
