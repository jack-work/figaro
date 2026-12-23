package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type rowDropper struct {
	*arialog.MemLog[[]json.RawMessage]
	drop uint64
}

func (l rowDropper) ScanRange(from, to uint64, yield func(arialog.Entry[[]json.RawMessage]) bool) {
	l.MemLog.ScanRange(from, to, func(e arialog.Entry[[]json.RawMessage]) bool {
		return e.LT == l.drop || yield(e)
	})
}

type quietBus struct{ Bus }

func (quietBus) PushDelta(message.Content) {}

func fiveRecords(t *testing.T) *arialog.MemLog[message.Message] {
	t.Helper()
	log := arialog.NewMemLog[message.Message]()
	for i := range 5 {
		appendProjectionMessage(t, log, "body "+strconv.Itoa(i))
	}
	return log
}

func bodyOf(seq RowSeq) BodyFunc {
	return func(w io.Writer) error {
		return WriteJSONWithRowSeq(w, struct {
			Rows []json.RawMessage `json:"rows"`
		}{}, "rows", seq)
	}
}

func readBody(ctx context.Context, seq RowSeq, streamed bool) ([]byte, error) {
	body, err := NewRequestBody(bodyOf(seq), streamed)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
	if err != nil {
		return nil, err
	}
	body.Attach(req)
	return io.ReadAll(req.Body)
}

// A row that stays missing fails the turn after its attempts. What was
// written of a body before the row was lost is no whole JSON.
func TestARowThatStaysMissingFailsTheTurn(t *testing.T) {
	for _, streamed := range []bool{true, false} {
		log := fiveRecords(t)
		rows := rowDropper{MemLog: arialog.NewMemLog[[]json.RawMessage](), drop: 3}
		attempts := 0
		err := SendWhole(context.Background(), "aria", quietBus{}, func(ctx context.Context, _ Bus) error {
			attempts++
			cfg := catchUpTestConfig(log, rows)
			cfg.Context, cfg.Provider = ctx, "test"
			seq, err := RequestRows(cfg)
			if err != nil {
				return err
			}
			raw, err := readBody(ctx, seq, streamed)
			if err == nil {
				t.Errorf("streamed=%v: a body with a row missing could be read whole: %s", streamed, raw)
			}
			if len(raw) > 0 && json.Valid(raw) {
				t.Errorf("streamed=%v: what was written before the row was lost is whole JSON: %s", streamed, raw)
			}
			return err
		})
		var lost *RowsLostError
		if !errors.As(err, &lost) || lost.FigaroLT != 2 || attempts != mostRowAttempts {
			t.Errorf("streamed=%v: %d attempts end with %v, want %d and the lost row after 2", streamed, attempts, err, mostRowAttempts)
		}
	}
}

// The brake and the pinned losses live as long as the process: a second run of
// a test must not meet what the first one left.
func ariaOfThisRun(t *testing.T) string { t.Helper(); return t.TempDir() }

// The owner cancels while the turn waits for its own first body: nothing is
// asked again, so nothing is cleared either.
func TestACancelInTheWaitForTheFirstBodyEndsTheTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := 0
	err := SendWhole(ctx, ariaOfThisRun(t), quietBus{}, func(attempt context.Context, _ Bus) error {
		attempts++
		req, err := http.NewRequestWithContext(attempt, http.MethodPost, "http://127.0.0.1/", nil)
		if err != nil {
			return err
		}
		body, err := NewRequestBody(func(io.Writer) error {
			<-attempt.Done()
			time.Sleep(20 * time.Millisecond)
			cancel()
			return nil
		}, true)
		if err != nil {
			return err
		}
		body.Attach(req)
		return loseRow(CatchUpConfig{Context: attempt, Provider: "test"}, 2)
	})
	if attempts != 1 || !errors.Is(err, context.Canceled) {
		t.Errorf("%d attempts, %v; want 1 and the cancel", attempts, err)
	}
}

// Who ends the turn, and when it is asked again, if a row was lost.
func TestWhenALostRowAsksAgain(t *testing.T) {
	refused := errors.New("HTTP 429")
	lose := func(ctx context.Context) error { return loseRow(CatchUpConfig{Context: ctx, Provider: "test"}, 2) }
	for _, tc := range []struct {
		name     string
		single   bool
		send     func(ctx context.Context, cancel func(), bus Bus) error
		attempts int
		want     error
	}{
		{"no answer", false, func(ctx context.Context, _ func(), _ Bus) error { return lose(ctx) }, 3, &RowsLostError{}},
		{"the transport reports the cancel", false, func(ctx context.Context, _ func(), _ Bus) error { _ = lose(ctx); return ctx.Err() }, 3, &RowsLostError{}},
		{"an answer with a status stands", false, func(ctx context.Context, _ func(), _ Bus) error { _ = lose(ctx); return refused }, 1, refused},
		{"an early event reached the bus", false, func(ctx context.Context, _ func(), bus Bus) error {
			bus.PushDelta(message.TextContent("early"))
			return lose(ctx)
		}, 1, &RowsLostError{}},
		{"the owner cancelled after it", false, func(ctx context.Context, cancel func(), _ Bus) error { err := lose(ctx); cancel(); return err }, 1, context.Canceled},
		{"the owner cancelled before it", false, func(ctx context.Context, cancel func(), _ Bus) error { cancel(); _ = lose(ctx); return ctx.Err() }, 1, context.Canceled},
		{"a pinned attempt that began a request", true, func(ctx context.Context, _ func(), _ Bus) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
			if err != nil {
				return err
			}
			body, err := NewRequestBody(func(io.Writer) error { return nil }, true)
			if err != nil {
				return err
			}
			body.Attach(req)
			return lose(ctx)
		}, 1, &RowsLostError{}},
		{"a pinned attempt that began none", true, func(ctx context.Context, _ func(), _ Bus) error { return lose(ctx) }, 3, &RowsLostError{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.single {
				ctx = WithSingleAttempt(ctx)
			}
			attempts := 0
			err := SendWhole(ctx, "aria", quietBus{}, func(ctx context.Context, bus Bus) error {
				attempts++
				return tc.send(ctx, cancel, bus)
			})
			var lost, wantLost *RowsLostError
			if attempts != tc.attempts || errors.As(err, &lost) != errors.As(tc.want, &wantLost) || lost == nil && !errors.Is(err, tc.want) {
				t.Errorf("%d attempts, %v; want %d, %v", attempts, err, tc.attempts, tc.want)
			}
		})
	}
	t.Run("a deadline stands", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		attempts := 0
		err := SendWhole(ctx, "aria", quietBus{}, func(ctx context.Context, _ Bus) error {
			attempts++
			<-ctx.Done()
			_ = lose(ctx)
			return ctx.Err()
		})
		if attempts != 1 || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%d attempts, %v; want 1 and the deadline", attempts, err)
		}
	})
}
