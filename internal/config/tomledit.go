package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

type Edit struct {
	Table  []string
	Key    string
	Value  any
	Delete bool
}

func SetKey(value any, path ...string) Edit {
	return Edit{Table: path[:len(path)-1], Key: path[len(path)-1], Value: value}
}

func DeleteKey(path ...string) Edit {
	return Edit{Table: path[:len(path)-1], Key: path[len(path)-1], Delete: true}
}

func DeleteTable(path ...string) Edit {
	return Edit{Table: path, Delete: true}
}

func EditTOMLFile(path string, mode os.FileMode, edits ...Edit) error {
	if target, err := os.Readlink(path); err == nil {
		return fmt.Errorf("%s is a link to %s; figaro will not replace it or write through it, so change it at its source", path, target)
	}
	src, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	want := map[string]any{}
	if len(src) > 0 {
		if _, err := toml.Decode(string(src), &want); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	}
	for _, e := range edits {
		applyEdit(want, e)
	}
	out, err := editLines(string(src), edits)
	if err == nil {
		got := map[string]any{}
		if _, derr := toml.Decode(out, &got); derr != nil || !reflect.DeepEqual(normalize(got), normalize(want)) {
			err = errors.New("line edit diverged")
		}
	}
	if err != nil {
		dropEmptyTables(want)
		var buf bytes.Buffer
		if eerr := toml.NewEncoder(&buf).Encode(want); eerr != nil {
			return eerr
		}
		out = buf.String()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(out); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func normalize(v map[string]any) map[string]any {
	var buf bytes.Buffer
	_ = toml.NewEncoder(&buf).Encode(v)
	out := map[string]any{}
	_, _ = toml.Decode(buf.String(), &out)
	dropEmptyTables(out)
	return out
}

func dropEmptyTables(m map[string]any) {
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			dropEmptyTables(sub)
			if len(sub) == 0 {
				delete(m, k)
			}
		}
	}
}

func applyEdit(doc map[string]any, e Edit) {
	t := doc
	for i, part := range e.Table {
		next, ok := t[part].(map[string]any)
		if !ok {
			if e.Delete {
				return
			}
			next = map[string]any{}
			t[part] = next
		}
		if e.Key == "" && e.Delete && i == len(e.Table)-1 {
			delete(t, part)
			return
		}
		t = next
	}
	if e.Delete {
		delete(t, e.Key)
		return
	}
	t[e.Key] = e.Value
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func keyText(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return fmt.Sprintf("%q", k)
}

func headerText(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = keyText(p)
	}
	return "[" + strings.Join(parts, ".") + "]"
}

func valueText(v any) (string, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(map[string]any{"v": v}); err != nil {
		return "", err
	}
	line := strings.TrimSpace(buf.String())
	if !strings.HasPrefix(line, "v = ") || strings.Contains(line, "\n") {
		return "", errors.New("not a one-line value")
	}
	return strings.TrimPrefix(line, "v = "), nil
}

type tomlLine struct {
	lines  []string
	header []string
	array  bool
	key    string
}

func splitKeyPath(s string) []string {
	var out []string
	var cur strings.Builder
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
				continue
			}
			if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '.':
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(out, strings.TrimSpace(cur.String()))
}

func depth(s string) (int, bool) {
	d, quote := 0, byte(0)
	if strings.Contains(s, `"""`) || strings.Contains(s, `'''`) {
		return 0, true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#':
			return d, false
		case c == '[' || c == '{':
			d++
		case c == ']' || c == '}':
			d--
		}
	}
	return d, false
}

func parseTOMLLines(src string) ([]tomlLine, error) {
	raw := strings.SplitAfter(src, "\n")
	if len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	var out []tomlLine
	for i := 0; i < len(raw); i++ {
		line := raw[i]
		trim := strings.TrimSpace(line)
		l := tomlLine{lines: []string{line}}
		switch {
		case trim == "" || strings.HasPrefix(trim, "#"):
		case strings.HasPrefix(trim, "[["):
			end := strings.Index(trim, "]]")
			if end < 0 {
				return nil, errors.New("bad header")
			}
			l.header, l.array = splitKeyPath(trim[2:end]), true
		case strings.HasPrefix(trim, "["):
			end := strings.Index(trim, "]")
			if end < 0 {
				return nil, errors.New("bad header")
			}
			l.header = splitKeyPath(trim[1:end])
		default:
			eq := strings.Index(trim, "=")
			if eq < 0 {
				return nil, errors.New("not a key line")
			}
			kp := splitKeyPath(trim[:eq])
			if len(kp) != 1 {
				return nil, errors.New("dotted key")
			}
			l.key = kp[0]
			d, multi := depth(trim[eq+1:])
			if multi {
				return nil, errors.New("multi-line string")
			}
			for d > 0 && i+1 < len(raw) {
				i++
				l.lines = append(l.lines, raw[i])
				n, _ := depth(raw[i])
				d += n
			}
		}
		out = append(out, l)
	}
	return out, nil
}

func sameKeyPath(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func editLines(src string, edits []Edit) (string, error) {
	ls, err := parseTOMLLines(src)
	if err != nil {
		return "", err
	}
	for _, e := range edits {
		if ls, err = editOne(ls, e); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	for _, l := range ls {
		for _, s := range l.lines {
			b.WriteString(s)
		}
	}
	return b.String(), nil
}

func sectionOf(ls []tomlLine, table []string) (start, end int, found bool) {
	if len(table) == 0 {
		end = len(ls)
		for i, l := range ls {
			if l.header != nil {
				end = i
				break
			}
		}
		return 0, end, true
	}
	for i, l := range ls {
		if l.header == nil || l.array || !sameKeyPath(l.header, table) {
			continue
		}
		end = len(ls)
		for j := i + 1; j < len(ls); j++ {
			if ls[j].header != nil {
				end = j
				break
			}
		}
		return i + 1, end, true
	}
	return 0, 0, false
}

func isUnder(h, table []string) bool {
	return len(h) >= len(table) && sameKeyPath(h[:len(table)], table)
}

func editOne(ls []tomlLine, e Edit) ([]tomlLine, error) {
	if e.Key == "" {
		var out []tomlLine
		skip := false
		for _, l := range ls {
			if l.header != nil {
				skip = isUnder(l.header, e.Table)
			}
			if !skip {
				out = append(out, l)
			}
		}
		return out, nil
	}
	start, end, found := sectionOf(ls, e.Table)
	if found {
		for i := start; i < end; i++ {
			if ls[i].key != e.Key {
				continue
			}
			if e.Delete {
				return append(ls[:i:i], ls[i+1:]...), nil
			}
			v, err := valueText(e.Value)
			if err != nil {
				return nil, err
			}
			ls[i] = tomlLine{lines: []string{keyText(e.Key) + " = " + v + "\n"}, key: e.Key}
			return ls, nil
		}
	}
	if e.Delete {
		return ls, nil
	}
	v, err := valueText(e.Value)
	if err != nil {
		return nil, err
	}
	line := tomlLine{lines: []string{keyText(e.Key) + " = " + v + "\n"}, key: e.Key}
	if found {
		at := end
		for at > start && ls[at-1].key == "" {
			at--
		}
		ensureNewline(ls, at)
		out := append([]tomlLine{}, ls[:at]...)
		out = append(out, line)
		return append(out, ls[at:]...), nil
	}
	ensureNewline(ls, len(ls))
	var out []tomlLine
	out = append(out, ls...)
	if len(out) > 0 {
		out = append(out, tomlLine{lines: []string{"\n"}})
	}
	out = append(out, tomlLine{lines: []string{headerText(e.Table) + "\n"}, header: e.Table}, line)
	return out, nil
}

func ensureNewline(ls []tomlLine, before int) {
	if before == 0 {
		return
	}
	last := &ls[before-1]
	s := last.lines[len(last.lines)-1]
	if !strings.HasSuffix(s, "\n") {
		last.lines[len(last.lines)-1] = s + "\n"
	}
}
