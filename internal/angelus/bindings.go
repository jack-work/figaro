package angelus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
)

// StartTime detects PID reuse.
type bindingEntry struct {
	PID       int    `json:"pid"`
	FigaroID  string `json:"figaro_id"`
	StartTime uint64 `json:"start_time"`
}

type bindingsFile struct {
	Version  int            `json:"version"`
	Bindings []bindingEntry `json:"bindings"`
}

// bindingsVersion is what the PID field means: v1 the caller's parent, v2
// the session leader. A mismatch is skipped, not translated.
const bindingsVersion = 2

var bindingsWrite sync.Mutex

var errBindingsSealed = errors.New("the stop is emptying the pid index; the bindings it held are saved")

// SaveBindings writes atomically, sorted so identical state writes identical bytes.
func SaveBindings(r *Registry, path string) error {
	if r == nil {
		return fmt.Errorf("nil registry")
	}

	bindingsWrite.Lock()
	defer bindingsWrite.Unlock()
	byFigaro, ok := r.PersistableBindings()
	if !ok {
		return errBindingsSealed
	}
	return writeBindings(byFigaro, path)
}

func (a *Angelus) sealBindings() {
	bindingsWrite.Lock()
	defer bindingsWrite.Unlock()
	held := a.Registry.SealBindings()
	if a.RuntimeDir == "" {
		return
	}
	if err := writeBindings(held, a.BindingsPath()); err != nil {
		slog.Warn("bindings save at the stop", "path", a.BindingsPath(), "err", err)
	}
}

func writeBindings(byFigaro map[string][]int, path string) error {
	ids := make([]string, 0, len(byFigaro))
	for id := range byFigaro {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var entries []bindingEntry
	for _, id := range ids {
		pids := byFigaro[id]
		sort.Ints(pids)
		for _, pid := range pids {
			entries = append(entries, bindingEntry{
				PID:       pid,
				FigaroID:  id,
				StartTime: pidStartTime(pid),
			})
		}
	}

	data, err := json.Marshal(bindingsFile{Version: bindingsVersion, Bindings: entries})
	if err != nil {
		return fmt.Errorf("marshal bindings: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("mkdir bindings: %w", err)
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("write bindings tmp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("rename bindings: %w", err)
	}
	return nil
}

// AriaRestorer opens an aria's endpoint; a rebind must not wake anything.
type AriaRestorer func(ariaID string) error

func RestoreBindings(r *Registry, path string, restore AriaRestorer) {
	if r == nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("bindings read", "path", path, "err", err)
		}
		return
	}

	var file bindingsFile
	if err := json.Unmarshal(data, &file); err != nil {
		slog.Warn("bindings parse", "path", path, "err", err)
		return
	}
	if file.Version != bindingsVersion {
		slog.Info("bindings from an older key scheme, skipping",
			"have", file.Version, "want", bindingsVersion, "dropped", len(file.Bindings))
		return
	}

	restored, skipped := 0, 0
	for _, b := range file.Bindings {
		if !isAlive(b.PID) {
			skipped++
			continue
		}
		if b.StartTime != 0 && pidStartTime(b.PID) != b.StartTime {
			slog.Info("bindings pid reused, skipping", "pid", b.PID)
			skipped++
			continue
		}
		if restore != nil {
			if err := restore(b.FigaroID); err != nil {
				slog.Warn("bindings restore", "figaro", b.FigaroID, "pid", b.PID, "err", err)
				skipped++
				continue
			}
		}
		if err := r.Bind(b.PID, b.FigaroID, 0); err != nil {
			slog.Warn("bindings bind", "pid", b.PID, "figaro", b.FigaroID, "err", err)
			skipped++
			continue
		}
		restored++
	}
	if restored > 0 || skipped > 0 {
		slog.Info("bindings restored", "restored", restored, "skipped", skipped)
	}
}

func PersistBindings(r *Registry, path string) {
	write := func() {
		if err := SaveBindings(r, path); err != nil && !errors.Is(err, errBindingsSealed) {
			slog.Warn("bindings save", "path", path, "err", err)
		}
	}
	write()
	for range r.BindingsChanged() {
		if r.BindingsSealed() {
			return
		}
		write()
	}
}

// pidStartTime returns field 22 of /proc/<pid>/stat, 0 on failure.
func pidStartTime(pid int) uint64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	i := bytes.LastIndexByte(data, ')')
	if i < 0 || i+1 >= len(data) {
		return 0
	}
	fields := bytes.Fields(data[i+1:])
	if len(fields) < 20 {
		return 0
	}
	v, err := strconv.ParseUint(string(fields[19]), 10, 64)
	if err != nil {
		return 0
	}
	return v
}
