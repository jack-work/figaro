package activation

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
)

const firstFD = 3

const (
	envPID     = "LISTEN_PID"
	envFDs     = "LISTEN_FDS"
	envNames   = "LISTEN_FDNAMES"
	envPidfdID = "LISTEN_PIDFDID"
)

type Sockets struct {
	files     map[string]*os.File
	listening map[string]net.Listener
}

func (s *Sockets) Active() bool { return s != nil && s.files != nil }

func (s *Sockets) Names() []string {
	if s == nil {
		return nil
	}
	names := make([]string, 0, len(s.files))
	for name := range s.files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (s *Sockets) Has(name string) bool {
	if s == nil {
		return false
	}
	_, ok := s.files[name]
	return ok
}

func (s *Sockets) Close() error {
	if s == nil {
		return nil
	}
	var err error
	for name, f := range s.files {
		delete(s.files, name)
		err = errors.Join(err, f.Close())
	}
	return err
}

func (s *Sockets) take(name string) (*os.File, bool) {
	if s == nil {
		return nil, false
	}
	f, ok := s.files[name]
	if ok {
		delete(s.files, name)
	}
	return f, ok
}

func (s *Sockets) Listener(name string) (net.Listener, bool, error) {
	f, ok := s.take(name)
	if !ok {
		return nil, false, nil
	}
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, true, fmt.Errorf("activation socket %q: %w", name, err)
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	if s.listening == nil {
		s.listening = map[string]net.Listener{}
	}
	s.listening[name] = ln
	return ln, true, nil
}

// Listening hands back every listener Listener made, so a start that fails
// after its doors took their sockets can still empty their queues.
func (s *Sockets) Listening() map[string]net.Listener {
	if s == nil {
		return nil
	}
	all := s.listening
	s.listening = nil
	return all
}

const Accepted = "connection"

func (s *Sockets) Conn(name string) (net.Conn, bool, error) {
	f, ok := s.take(name)
	if !ok {
		return nil, false, nil
	}
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, true, fmt.Errorf("activation socket %q: %w", name, err)
	}
	return c, true, nil
}

func Take(getenv func(string) string, unsetenv func(string) error, pid int) (*Sockets, error) {
	raw := getenv(envFDs)
	owner := getenv(envPID)
	names := getenv(envNames)
	for _, k := range []string{envPID, envFDs, envNames, envPidfdID} {
		_ = unsetenv(k)
	}
	if raw == "" || owner == "" {
		return &Sockets{}, nil
	}
	target, err := strconv.Atoi(owner)
	if err != nil {
		return &Sockets{}, fmt.Errorf("%s=%q is not a pid", envPID, owner)
	}
	if target != pid {
		return &Sockets{}, nil
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count < 0 {
		return &Sockets{}, fmt.Errorf("%s=%q is not a count", envFDs, raw)
	}
	for i := 0; i < count; i++ {
		closeOnExec(firstFD + i)
	}
	var labels []string
	if names != "" {
		labels = strings.Split(names, ":")
	}
	s := &Sockets{files: make(map[string]*os.File, count)}
	for i := 0; i < count; i++ {
		fd := firstFD + i
		name := ""
		if i < len(labels) {
			name = labels[i]
		}
		if name == "" {
			name = unnamed(fd, s.files)
		}
		f := os.NewFile(uintptr(fd), name)
		if _, dup := s.files[name]; dup {
			_ = f.Close()
			_ = s.Close()
			for j := i + 1; j < count; j++ {
				if rest := os.NewFile(uintptr(firstFD+j), ""); rest != nil {
					_ = rest.Close()
				}
			}
			return nil, fmt.Errorf("systemd passed two sockets named %q; give each its own FileDescriptorName", name)
		}
		s.files[name] = f
	}
	return s, nil
}

const Unnamed = "unknown"

func unnamed(fd int, taken map[string]*os.File) string {
	if _, ok := taken[Unnamed]; !ok {
		return Unnamed
	}
	return Unnamed + ":" + strconv.Itoa(fd)
}

func (s *Sockets) TakeAll() map[string]*os.File {
	if s == nil || s.files == nil {
		return nil
	}
	all := s.files
	s.files = map[string]*os.File{}
	return all
}

func TakeEnv() (*Sockets, error) {
	return Take(os.Getenv, os.Unsetenv, os.Getpid())
}
