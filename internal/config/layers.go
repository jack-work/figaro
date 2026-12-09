package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

const BaseEnv = "FIGARO_CONFIG_BASE"

func BaseDirs() []string {
	var out []string
	for _, d := range filepath.SplitList(os.Getenv(BaseEnv)) {
		if d == "" {
			continue
		}
		if abs, err := filepath.Abs(d); err == nil {
			d = abs
		}
		out = append(out, filepath.Clean(d))
	}
	return out
}

func (l *Loaded) Layers() []string {
	if l == nil {
		return nil
	}
	var out []string
	add := func(d string) {
		if d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	for _, b := range l.Bases {
		add(b)
	}
	if p := l.Config.ConfigProfile; p != "" {
		for _, b := range l.Bases {
			add(filepath.Join(b, "profiles", p))
		}
	}
	if !l.ReadOnly {
		add(l.ConfigDir)
	}
	return out
}

func (l *Loaded) IsBase(dir string) bool {
	if l == nil {
		return false
	}
	for _, b := range l.Bases {
		if dir == b || strings.HasPrefix(dir, b+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (l *Loaded) LayerFile(name string) string {
	layers := l.Layers()
	for i := len(layers) - 1; i >= 0; i-- {
		p := filepath.Join(layers[i], name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return filepath.Join(l.dir(), name)
}

func (l *Loaded) layerFiles(name string) []string {
	var out []string
	for _, d := range l.Layers() {
		p := filepath.Join(d, name)
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func (l *Loaded) Origin(key string) string {
	if l == nil {
		return ""
	}
	return l.origin[key]
}

func (l *Loaded) BaseOrigins(key string) []string {
	if l == nil {
		return nil
	}
	seen := map[string]bool{}
	for k, file := range l.origin {
		if (k == key || strings.HasPrefix(k, key+".")) && l.IsBase(filepath.Dir(file)) {
			seen[file] = true
		}
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

type BaseOwnedError struct {
	Key   string
	Files []string
}

func (e *BaseOwnedError) Error() string {
	return fmt.Sprintf("%s is set by %s; change it in the source of that base, not here", e.Key, strings.Join(e.Files, " and "))
}

func (l *Loaded) RefuseBaseOwned(key string) error {
	if files := l.BaseOrigins(key); len(files) > 0 {
		return &BaseOwnedError{Key: key, Files: files}
	}
	return nil
}

func readTOMLMap(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	doc := map[string]any{}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return doc, nil
}

func mergeTOML(dst, src map[string]any, prefix, file string, origin map[string]string) {
	for k, v := range src {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		sub, isTable := v.(map[string]any)
		if have, ok := dst[k].(map[string]any); ok && isTable {
			mergeTOML(have, sub, key, file, origin)
			continue
		}
		for o := range origin {
			if o == key || strings.HasPrefix(o, key+".") {
				delete(origin, o)
			}
		}
		if isTable {
			fresh := map[string]any{}
			dst[k] = fresh
			mergeTOML(fresh, sub, key, file, origin)
			continue
		}
		dst[k] = v
		origin[key] = file
	}
}

func encodeTOML(doc map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type configLayers struct {
	data    []byte
	files   []string
	origin  map[string]string
	profile string
}

func mergeConfigLayers(overlay string, bases []string, readOnly bool) (*configLayers, error) {
	type doc struct {
		path string
		m    map[string]any
	}
	read := func(dir string) (doc, error) {
		p := filepath.Join(dir, "config.toml")
		m, err := readTOMLMap(p)
		return doc{p, m}, err
	}
	var baseDocs []doc
	for _, b := range bases {
		d, err := read(b)
		if err != nil {
			return nil, err
		}
		baseDocs = append(baseDocs, d)
	}
	var top doc
	if !readOnly {
		d, err := read(overlay)
		if err != nil {
			return nil, err
		}
		top = d
	}
	profile := ""
	for _, d := range append([]doc{top}, reversed(baseDocs)...) {
		if s, ok := d.m["config_profile"].(string); ok && s != "" {
			profile = s
			break
		}
	}
	if strings.ContainsAny(profile, `/\`) || profile == "." || profile == ".." {
		return nil, fmt.Errorf("config_profile %q: want a plain directory name under profiles/", profile)
	}
	order := slices.Clone(baseDocs)
	if profile != "" {
		for _, b := range bases {
			d, err := read(filepath.Join(b, "profiles", profile))
			if err != nil {
				return nil, err
			}
			if _, ok := d.m["config_profile"]; ok {
				return nil, fmt.Errorf("%s: config_profile is read from the overlay and the base entries, never from a profile", d.path)
			}
			order = append(order, d)
		}
	}
	if !readOnly {
		order = append(order, top)
	}
	out := &configLayers{origin: map[string]string{}, profile: profile}
	merged := map[string]any{}
	for _, d := range order {
		if d.m == nil {
			continue
		}
		out.files = append(out.files, d.path)
		mergeTOML(merged, d.m, "", d.path, out.origin)
	}
	data, err := encodeTOML(merged)
	if err != nil {
		return nil, fmt.Errorf("merge config layers: %w", err)
	}
	out.data = data
	return out, nil
}

func reversed[T any](in []T) []T {
	out := slices.Clone(in)
	slices.Reverse(out)
	return out
}

func refuseInBase(bases []string) error {
	for _, b := range bases {
		info, err := os.Stat(b)
		if err != nil {
			return fmt.Errorf("config base %s: %w", b, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("config base %s is not a directory", b)
		}
		if keys, _ := filepath.Glob(filepath.Join(b, "troupes", "*.key")); len(keys) > 0 {
			return fmt.Errorf("%s: a config base never holds a troupe key; a sealed key lives in the state dir", keys[0])
		}
		if _, err := os.Lstat(filepath.Join(b, "loadouts")); err == nil {
			return fmt.Errorf("%s: a base carries outfits/, never the pre-rename loadouts/", filepath.Join(b, "loadouts"))
		}
		if _, err := os.Stat(filepath.Join(b, "daemon.env")); err == nil {
			return fmt.Errorf("%s: daemon.env holds secrets and never sits in a config base", filepath.Join(b, "daemon.env"))
		}
		entries, _ := os.ReadDir(filepath.Join(b, "providers"))
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".toml") {
				continue
			}
			p := filepath.Join(b, "providers", e.Name())
			if err := refuseSecrets(p); err != nil {
				return err
			}
		}
	}
	return nil
}

func refuseSecrets(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var pa ProviderAuth
	if err := toml.Unmarshal(data, &pa); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	var held []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"api_key", pa.APIKey != ""},
		{"access_token", pa.AccessToken != ""},
		{"refresh_token", pa.RefreshToken != ""},
	} {
		if f.set {
			held = append(held, f.name)
		}
	}
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	headers, _ := doc["headers"].(map[string]any)
	for name := range headers {
		if secretHeader(name) {
			held = append(held, "headers."+name)
		}
	}
	if oauth, ok := doc["oauth"].(map[string]any); ok {
		held = append(held, secretKeys("oauth", oauth)...)
	}
	transports, _ := doc["transport_headers"].(map[string]any)
	for transport, v := range transports {
		headers, _ := v.(map[string]any)
		for name := range headers {
			if secretHeader(name) {
				held = append(held, "transport_headers."+transport+"."+name)
			}
		}
	}
	sort.Strings(held)
	if len(held) > 0 {
		return fmt.Errorf("%s: a config base is world-readable store content and never holds a secret (%s); keep it in the overlay, or name it by api_key_file or cred", path, strings.Join(held, ", "))
	}
	return nil
}

func (l *Loaded) mergedTOMLFiles(files []string, target any) error {
	if len(files) == 1 {
		data, err := os.ReadFile(files[0])
		if err != nil {
			return fmt.Errorf("read %s: %w", files[0], err)
		}
		if err := toml.Unmarshal(data, target); err != nil {
			return fmt.Errorf("parse %s: %w", files[0], err)
		}
		return nil
	}
	merged := map[string]any{}
	for _, f := range files {
		m, err := readTOMLMap(f)
		if err != nil {
			return err
		}
		mergeTOML(merged, m, "", f, map[string]string{})
	}
	data, err := encodeTOML(merged)
	if err != nil {
		return fmt.Errorf("merge %s: %w", strings.Join(files, ", "), err)
	}
	if err := toml.Unmarshal(data, target); err != nil {
		return fmt.Errorf("parse %s: %w", strings.Join(files, ", "), err)
	}
	return nil
}

func (l *Loaded) ProviderFiles(name string) []string {
	if l == nil {
		return nil
	}
	if len(l.Bases) == 0 {
		p := l.ProviderAuthPath(name)
		if _, err := os.Stat(p); err != nil {
			return nil
		}
		return []string{p}
	}
	return l.layerFiles(filepath.Join("providers", name+".toml"))
}

func (l *Loaded) ProviderExists(name string) bool { return len(l.ProviderFiles(name)) > 0 }

func (l *Loaded) ReadProviderFile(name string) (where string, data []byte, err error) {
	files := l.ProviderFiles(name)
	switch len(files) {
	case 0:
		return l.ProviderAuthPath(name), nil, nil
	case 1:
		data, err := os.ReadFile(files[0])
		if err != nil && !os.IsNotExist(err) {
			return files[0], nil, err
		}
		return files[0], data, nil
	}
	where = strings.Join(files, " under ")
	merged := map[string]any{}
	for _, f := range files {
		m, err := readTOMLMap(f)
		if err != nil {
			return where, nil, err
		}
		mergeTOML(merged, m, "", f, map[string]string{})
	}
	data, err = encodeTOML(merged)
	return where, data, err
}

func (l *Loaded) RefuseBaseFile(name string) error {
	p := l.LayerFile(name)
	if l.IsBase(filepath.Dir(p)) {
		return &BaseOwnedError{Key: name, Files: []string{p}}
	}
	return l.RefuseLocked("file:" + name)
}

func (l *Loaded) RefuseProviderKeys(name string, keys ...string) error {
	if err := l.RefuseLocked("provider:" + name); err != nil {
		return err
	}
	merged := map[string]any{}
	origins := map[string]string{}
	for _, p := range l.ProviderFiles(name) {
		doc, err := readTOMLMap(p)
		if err != nil {
			return err
		}
		mergeTOML(merged, doc, "", p, origins)
	}
	for _, key := range keys {
		for k, p := range origins {
			if (k == key || strings.HasPrefix(k, key+".")) && l.IsBase(filepath.Dir(p)) {
				return &BaseOwnedError{Key: "provider " + name + "." + key, Files: []string{p}}
			}
		}
	}
	return nil
}

func secretKeys(at string, table map[string]any) []string {
	var held []string
	for k, v := range table {
		switch v := v.(type) {
		case map[string]any:
			held = append(held, secretKeys(at+"."+k, v)...)
		case []map[string]any:
			for i, sub := range v {
				held = append(held, secretKeys(fmt.Sprintf("%s.%s[%d]", at, k, i), sub)...)
			}
		case []any:
			for i, e := range v {
				if sub, ok := e.(map[string]any); ok {
					held = append(held, secretKeys(fmt.Sprintf("%s.%s[%d]", at, k, i), sub)...)
				}
			}
		default:
			if secretKeyName(k) {
				held = append(held, at+"."+k)
			}
		}
	}
	return held
}

func secretKeyName(name string) bool {
	n := snakeName(name)
	switch n {
	case "secret", "password", "private_key", "api_key":
		return true
	}
	for _, suffix := range []string{"_secret", "_password", "token", "token_prev", "assertion"} {
		if strings.HasSuffix(n, suffix) {
			return true
		}
	}
	return false
}

func snakeName(name string) string {
	rs := []rune(name)
	var b strings.Builder
	for i, r := range rs {
		if r == '-' {
			b.WriteByte('_')
			continue
		}
		if i > 0 && unicode.IsUpper(r) {
			prev := rs[i-1]
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func secretHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "cookie", "x-api-key", "api-key", "x-goog-api-key":
		return true
	}
	return false
}

func (l *Loaded) RefuseProviderHeaders(name string, headers []string) error {
	if err := l.RefuseLocked("provider:" + name); err != nil {
		return err
	}
	for _, p := range l.ProviderFiles(name) {
		if !l.IsBase(filepath.Dir(p)) {
			continue
		}
		doc, err := readTOMLMap(p)
		if err != nil {
			return err
		}
		have, _ := doc["headers"].(map[string]any)
		for existing := range have {
			for _, h := range headers {
				if strings.EqualFold(existing, h) {
					return &BaseOwnedError{Key: "provider " + name + ".headers." + existing, Files: []string{p}}
				}
			}
		}
	}
	return nil
}
