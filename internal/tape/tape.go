package tape

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

const FormatVersion = 1

type Header struct {
	Tape    int    `json:"tape"`
	Aria    string `json:"aria"`
	Started string `json:"started"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	Term    string `json:"term,omitempty"`
	Binary  string `json:"binary,omitempty"`
	Command string `json:"command,omitempty"`
	Note    string `json:"note,omitempty"`
	Model   *Model `json:"model,omitempty"`
}

type Model struct {
	Provider      string `json:"provider,omitempty"`
	Name          string `json:"name,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"`
	MaxOutput     int    `json:"max_output,omitempty"`
}

type Direction string

const (
	In  Direction = "in"
	Out Direction = "out"
)

type Frame struct {
	T   float64         `json:"t"`
	Dir Direction       `json:"dir"`
	Msg json.RawMessage `json:"msg"`
}

func (f Frame) At() time.Duration { return time.Duration(f.T * float64(time.Second)) }

func (f Frame) Method() string {
	var m struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(f.Msg, &m)
	return m.Method
}

func (f Frame) ID() int64 {
	var m struct {
		ID *int64 `json:"id"`
	}
	if json.Unmarshal(f.Msg, &m) != nil || m.ID == nil {
		return -1
	}
	return *m.ID
}

type Writer struct {
	mu    sync.Mutex
	w     io.WriteCloser
	buf   *bufio.Writer
	start time.Time
	now   func() time.Time
	err   error
}

func Create(path string, h Header) (*Writer, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return NewWriter(f, h)
}

func NewWriter(w io.WriteCloser, h Header) (*Writer, error) {
	start := time.Now()
	h.Tape = FormatVersion
	if h.Started == "" {
		h.Started = start.Format(time.RFC3339Nano)
	} else if t, err := time.Parse(time.RFC3339Nano, h.Started); err == nil {
		start = t
	}
	tw := &Writer{w: w, buf: bufio.NewWriter(w), start: start, now: time.Now}
	line, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if _, err := tw.buf.Write(append(line, '\n')); err != nil {
		return nil, err
	}
	return tw, tw.buf.Flush()
}

func (t *Writer) Frame(dir Direction, msg []byte) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return
	}
	rec := Frame{T: t.now().Sub(t.start).Seconds(), Dir: dir, Msg: json.RawMessage(msg)}
	line, err := json.Marshal(rec)
	if err != nil {
		t.err = err
		return
	}
	if _, err := t.buf.Write(append(line, '\n')); err != nil {
		t.err = err
		return
	}
	if err := t.buf.Flush(); err != nil {
		t.err = err
	}
}

func (t *Writer) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	err := t.buf.Flush()
	if t.err != nil {
		err = t.err
	}
	if cerr := t.w.Close(); err == nil {
		err = cerr
	}
	return err
}

func Tap(c net.Conn, w *Writer) net.Conn {
	if w == nil {
		return c
	}
	return &tapped{Conn: c, w: w}
}

type tapped struct {
	net.Conn
	w   *Writer
	in  lineSplitter
	out lineSplitter
}

func (t *tapped) Read(p []byte) (int, error) {
	n, err := t.Conn.Read(p)
	if n > 0 {
		t.in.feed(p[:n], func(line []byte) { t.w.Frame(In, line) })
	}
	return n, err
}

func (t *tapped) Write(p []byte) (int, error) {
	n, err := t.Conn.Write(p)
	if n > 0 {
		t.out.feed(p[:n], func(line []byte) { t.w.Frame(Out, line) })
	}
	return n, err
}

type lineSplitter struct{ rem []byte }

func (s *lineSplitter) feed(b []byte, emit func([]byte)) {
	s.rem = append(s.rem, b...)
	for {
		i := indexByte(s.rem, '\n')
		if i < 0 {
			return
		}
		line := s.rem[:i]
		if len(line) > 0 {
			cp := make([]byte, len(line))
			copy(cp, line)
			emit(cp)
		}
		s.rem = s.rem[i+1:]
	}
}

func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func Read(path string) (Header, []Frame, error) {
	f, err := os.Open(path)
	if err != nil {
		return Header{}, nil, err
	}
	defer f.Close()
	return ReadFrom(f)
}

func ReadFrom(r io.Reader) (Header, []Frame, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var h Header
	if !sc.Scan() {
		return h, nil, fmt.Errorf("tape: empty")
	}
	if err := json.Unmarshal(sc.Bytes(), &h); err != nil {
		return h, nil, fmt.Errorf("tape: bad header: %w", err)
	}
	if h.Tape != FormatVersion {
		return h, nil, fmt.Errorf("tape: format v%d, this build speaks v%d", h.Tape, FormatVersion)
	}
	var frames []Frame
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var fr Frame
		if err := json.Unmarshal(sc.Bytes(), &fr); err != nil {
			return h, nil, fmt.Errorf("tape: bad frame %d: %w", len(frames)+1, err)
		}
		frames = append(frames, fr)
	}
	return h, frames, sc.Err()
}
