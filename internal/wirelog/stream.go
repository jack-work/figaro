package wirelog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	figOtel "github.com/jack-work/figaro/internal/otel"
)

const (
	StreamMethodWS  = "WS"
	StreamMethodSSE = "SSE"

	maxEventTypes  = 24
	maxTokenLen    = 48
	maxErrClassLen = 64

	otherEventType = "other"
)

var streamStatuses = map[string]bool{
	"ok": true, "completed": true, "incomplete": true, "failed": true,
	"error": true, "canceled": true, "cancelled": true, "interrupted": true,
	"timeout": true, "refused": true, "closed": true, "unknown": true,
}

func StreamStatus(status string) string {
	tok := sanitizeToken(status, maxTokenLen)
	if tok == "" {
		return ""
	}
	if streamStatuses[tok] {
		if tok == "cancelled" {
			return "canceled"
		}
		return tok
	}
	return "other"
}

type StreamOption func(*Stream)

func WithEventVocabulary(names ...string) StreamOption {
	return func(s *Stream) {
		if s.vocab == nil {
			s.vocab = make(map[string]bool, len(names))
		}
		for _, n := range names {
			if tok := sanitizeToken(n, maxTokenLen); tok != "" {
				s.vocab[tok] = true
			}
		}
	}
}

type StreamStats struct {
	Status   string `json:"status,omitempty"`
	ErrClass string `json:"err_class,omitempty"`

	Events        int64 `json:"events"`
	UnknownEvents int64 `json:"unknown_events,omitempty"`
	RespBytes     int64 `json:"resp_bytes,omitempty"`

	FirstEventMS    int64 `json:"first_event_ms,omitempty"`
	FirstToolMS     int64 `json:"first_tool_ms,omitempty"`
	FirstArgumentMS int64 `json:"first_argument_ms,omitempty"`

	ArgumentDeltas    int64 `json:"argument_deltas,omitempty"`
	ArgumentBytes     int64 `json:"argument_bytes,omitempty"`
	ArgumentUnmatched int64 `json:"argument_unmatched,omitempty"`

	EventTypes   map[string]int64 `json:"event_types,omitempty"`
	TypesDropped int64            `json:"types_dropped,omitempty"`
}

type Stream struct {
	ctx      context.Context
	seq      uint64
	aria     string
	method   string
	endpoint string
	started  time.Time

	mu        sync.Mutex
	done      bool
	status    string
	errClass  string
	reqBytes  int64
	respBytes int64

	events  int64
	unknown int64

	firstEvent time.Duration
	firstTool  time.Duration
	firstArg   time.Duration

	argDeltas    int64
	argBytes     int64
	argUnmatched int64

	types        map[string]int64
	typesDropped int64

	vocab map[string]bool
}

func BeginStream(ctx context.Context, aria, method, endpoint string, opts ...StreamOption) *Stream {
	if ctx == nil {
		ctx = context.Background()
	}
	if method == "" {
		method = StreamMethodWS
	}
	if aria == "" {
		if c, ok := cfgFromContext(ctx); ok {
			aria = c.aria
		}
	}
	s := &Stream{
		ctx:      ctx,
		aria:     aria,
		method:   method,
		endpoint: SanitizeEndpoint(endpoint),
		started:  time.Now(),
		types:    make(map[string]int64, 8),
	}
	for _, opt := range opts {
		opt(s)
	}
	departStream(s)
	return s
}

func (s *Stream) RequestBytes(n int64) {
	if s == nil || n <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	s.reqBytes += n
}

func (s *Stream) Event(eventType string, receivedBytes int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	since := time.Since(s.started)
	s.events++
	if receivedBytes > 0 {
		s.respBytes += int64(receivedBytes)
	}
	if s.firstEvent == 0 {
		s.firstEvent = since
	}
	name := otherEventType
	if len(s.vocab) > 0 {
		name = s.bucket(sanitizeToken(eventType, maxTokenLen))
	}
	if _, ok := s.types[name]; !ok && len(s.types) >= maxEventTypes {
		s.typesDropped++
		return
	}
	s.types[name]++
}

func (s *Stream) UnknownEvent() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	s.unknown++
}

func (s *Stream) ToolStart() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.firstTool != 0 {
		return
	}
	s.firstTool = time.Since(s.started)
}

func (s *Stream) ArgumentDelta(bytes int, matched bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	if s.firstArg == 0 {
		s.firstArg = time.Since(s.started)
	}
	s.argDeltas++
	if bytes > 0 {
		s.argBytes += int64(bytes)
	}
	if !matched {
		s.argUnmatched++
	}
}

func (s *Stream) Finish(status string, err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.status = StreamStatus(status)
	s.errClass = ErrorClass(err)
	if s.status == "" {
		if s.errClass == "" {
			s.status = "ok"
		} else {
			s.status = "error"
		}
	}
	stats := s.snapshotLocked()
	ctx, aria, method, endpoint := s.ctx, s.aria, s.method, s.endpoint
	reqBytes, started, seq := s.reqBytes, s.started, s.seq
	s.mu.Unlock()

	arriveStream(seq)

	d := time.Since(started)
	logStream(ctx, aria, method, endpoint, d, reqBytes, stats)
	emitStreamMeta(ctx, aria, method, endpoint, d, reqBytes, stats)
}

func (s *Stream) Stats() StreamStats {
	if s == nil {
		return StreamStats{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *Stream) row() InFlight {
	s.mu.Lock()
	st := s.snapshotLocked()
	reqBytes := s.reqBytes
	s.mu.Unlock()
	return InFlight{
		Seq: s.seq, Aria: s.aria, Method: s.method, URL: s.endpoint,
		StartedAt: s.started, ReqBytes: reqBytes, Stream: &st,
	}
}

func (s *Stream) snapshotLocked() StreamStats {
	st := StreamStats{
		Status:            s.status,
		ErrClass:          s.errClass,
		Events:            s.events,
		UnknownEvents:     s.unknown,
		RespBytes:         s.respBytes,
		FirstEventMS:      millis(s.firstEvent),
		FirstToolMS:       millis(s.firstTool),
		FirstArgumentMS:   millis(s.firstArg),
		ArgumentDeltas:    s.argDeltas,
		ArgumentBytes:     s.argBytes,
		ArgumentUnmatched: s.argUnmatched,
		TypesDropped:      s.typesDropped,
	}
	if len(s.types) > 0 {
		st.EventTypes = make(map[string]int64, len(s.types))
		for k, v := range s.types {
			st.EventTypes[k] = v
		}
	}
	return st
}

func millis(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	if ms := d.Milliseconds(); ms > 0 {
		return ms
	}
	return 1
}

const StreamAttrPrefix = "stream_"

const StreamEventTypeAttrPrefix = "stream_event_"

func logStream(ctx context.Context, aria, method, endpoint string, d time.Duration, reqBytes int64, st StreamStats) {
	level := slog.LevelInfo
	if st.ErrClass != "" || (st.Status != "ok" && st.Status != "completed") {
		level = slog.LevelWarn
	} else if st.ArgumentUnmatched > 0 || st.UnknownEvents > 0 {
		level = slog.LevelWarn
	}

	attrs := []any{
		"aria", aria,
		"method", method,
		"url", endpoint,
		"duration_ms", d.Milliseconds(),
		"req_bytes", reqBytes,
		"stream_status", st.Status,
		"stream_events", st.Events,
		"resp_bytes", st.RespBytes,
	}
	if st.ErrClass != "" {
		attrs = append(attrs, "stream_err_class", st.ErrClass)
	}
	if st.UnknownEvents > 0 {
		attrs = append(attrs, "stream_unknown_events", st.UnknownEvents)
	}
	if st.FirstEventMS > 0 {
		attrs = append(attrs, "stream_first_event_ms", st.FirstEventMS)
	}
	if st.FirstToolMS > 0 {
		attrs = append(attrs, "stream_first_tool_ms", st.FirstToolMS)
	}
	if st.FirstArgumentMS > 0 {
		attrs = append(attrs, "stream_first_argument_ms", st.FirstArgumentMS)
	}
	if st.ArgumentDeltas > 0 {
		attrs = append(attrs, "stream_argument_deltas", st.ArgumentDeltas,
			"stream_argument_bytes", st.ArgumentBytes)
	}
	if st.ArgumentUnmatched > 0 {
		attrs = append(attrs, "stream_argument_unmatched", st.ArgumentUnmatched)
	}
	if st.TypesDropped > 0 {
		attrs = append(attrs, "stream_types_dropped", st.TypesDropped)
	}
	for name, n := range st.EventTypes {
		attrs = append(attrs, StreamEventTypeAttrPrefix+name, n)
	}
	slog.Default().Log(ctx, level, RoundLog, attrs...)
}

func emitStreamMeta(ctx context.Context, aria, method, endpoint string, d time.Duration, reqBytes int64, st StreamStats) {
	attrs := []attribute.KeyValue{
		attribute.String("http.method", method),
		attribute.String("http.url", endpoint),
		attribute.Int64("http.duration_ms", d.Milliseconds()),
		attribute.Int64("http.req_bytes", reqBytes),
		attribute.Int64("http.resp_bytes", st.RespBytes),
		attribute.String("stream.status", st.Status),
		attribute.Int64("stream.events", st.Events),
	}
	if aria != "" {
		attrs = append(attrs, attribute.String("figaro.aria", aria))
	}
	if st.ErrClass != "" {
		attrs = append(attrs, attribute.String("stream.err_class", st.ErrClass))
	}
	if st.UnknownEvents > 0 {
		attrs = append(attrs, attribute.Int64("stream.unknown_events", st.UnknownEvents))
	}
	if st.FirstEventMS > 0 {
		attrs = append(attrs, attribute.Int64("stream.first_event_ms", st.FirstEventMS))
	}
	if st.FirstToolMS > 0 {
		attrs = append(attrs, attribute.Int64("stream.first_tool_ms", st.FirstToolMS))
	}
	if st.FirstArgumentMS > 0 {
		attrs = append(attrs, attribute.Int64("stream.first_argument_ms", st.FirstArgumentMS))
	}
	if st.ArgumentDeltas > 0 {
		attrs = append(attrs,
			attribute.Int64("stream.argument_deltas", st.ArgumentDeltas),
			attribute.Int64("stream.argument_bytes", st.ArgumentBytes))
	}
	if st.ArgumentUnmatched > 0 {
		attrs = append(attrs, attribute.Int64("stream.argument_unmatched", st.ArgumentUnmatched))
	}
	figOtel.Event(ctx, "provider.stream", attrs...)
}

type diagnosticCoder interface{ DiagnosticCode() string }

func ErrorClass(err error) string {
	if err == nil {
		return ""
	}
	var dc diagnosticCoder
	if errors.As(err, &dc) {
		if code := sanitizeToken(dc.DiagnosticCode(), maxErrClassLen); code != "" {
			return code
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, net.ErrClosed):
		return "closed"
	case errors.Is(err, io.ErrClosedPipe):
		return "closed"
	}
	var ne net.Error
	if errors.As(err, &ne) {
		if ne.Timeout() {
			return "net_timeout"
		}
		return "net"
	}
	return sanitizeToken(strings.ToLower(typeName(err)), maxErrClassLen)
}

func typeName(err error) string {
	name := fmt.Sprintf("%T", err)
	name = strings.TrimPrefix(name, "*")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

func sanitizeToken(s string, max int) string {
	s = strings.TrimSpace(strings.ToLower(s))
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= max {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
			b.WriteRune(r)
		default:
			return strings.Trim(b.String(), "_-.")
		}
	}
	return strings.Trim(b.String(), "_-.")
}

func (s *Stream) bucket(name string) string {
	if name != "" && s.vocab[name] {
		return name
	}
	return otherEventType
}

const InvalidEndpoint = "<invalid-endpoint>"

func SanitizeEndpoint(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Scheme == "" || u.Host == "" {
		return InvalidEndpoint
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}
