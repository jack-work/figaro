package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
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

func attemptContext(memory *RowsMemory) context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	return context.WithValue(ctx, rowsAttemptKey{}, &rowsAttempt{aria: "aria", memory: memory, lost: cancel})
}

// What an agent hands to its turns: one memory while it is awake, and a new
// one for each waking.
func memoryOfEachTurn(asleep bool) func() *RowsMemory {
	kept := &RowsMemory{}
	return func() *RowsMemory {
		if asleep {
			return &RowsMemory{}
		}
		return kept
	}
}

func whetherAsleep(asleep bool) string {
	return map[bool]string{false: "awake", true: "asleep after each turn"}[asleep]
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
		err := SendWhole(context.Background(), "aria", nil, quietBus{}, func(ctx context.Context, _ Bus) error {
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

// Whoever reads the body when it breaks off, or after, is told of the lost
// row: another error would pass for an answer and end the turn at once.
func TestARowThatIsLostIsWhatTheReaderSees(t *testing.T) {
	ctx := attemptContext(&RowsMemory{})
	body, err := NewRequestBody(func(w io.Writer) error {
		for {
			if _, err := io.WriteString(w, "x"); err != nil {
				return err
			}
		}
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
	if err != nil {
		t.Fatal(err)
	}
	body.Attach(req)
	_ = loseRow(CatchUpConfig{Context: ctx, Provider: "test"}, 2)
	attemptOf(ctx).bodies.Wait()
	var lost *RowsLostError
	if _, err := io.ReadAll(req.Body); !errors.As(err, &lost) {
		t.Errorf("the reader of the broken body sees %v, want the lost row", err)
	}
}

type unreadUntilCleared struct {
	*arialog.MemLog[[]json.RawMessage]
	drop    *uint64
	cleared *int
}

func (l unreadUntilCleared) ScanRange(from, to uint64, yield func(arialog.Entry[[]json.RawMessage]) bool) {
	rowDropper{MemLog: l.MemLog, drop: *l.drop}.ScanRange(from, to, yield)
}

func (l unreadUntilCleared) Clear() error {
	*l.drop = 0
	*l.cleared++
	return l.MemLog.Clear()
}

// A row that is counted but never reads is derived again on the last attempt,
// once, and the turn goes out whole.
func TestARowThatIsCountedButDoesNotReadIsDerivedAgain(t *testing.T) {
	log := fiveRecords(t)
	drop, cleared, attempts := uint64(3), 0, 0
	rows := unreadUntilCleared{MemLog: arialog.NewMemLog[[]json.RawMessage](), drop: &drop, cleared: &cleared}
	var sent int
	if err := SendWhole(context.Background(), "aria", nil, quietBus{}, func(ctx context.Context, _ Bus) error {
		attempts++
		cfg := catchUpTestConfig(log, rows)
		cfg.Context, cfg.Provider = ctx, "test"
		seq, err := RequestRows(cfg)
		if err != nil {
			return err
		}
		got, _ := CollectRows(seq)
		sent = len(got)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if sent != 5 || attempts != 3 || cleared != 1 {
		t.Fatalf("sent %d rows in %d attempts with %d clears, want 5, 3 and 1", sent, attempts, cleared)
	}
}

// A pinned attempt that began a request is not run again, so its turn may fail
// on such a row. That turn clears the rows, and the next one derives them.
func TestARowThatDoesNotReadOnAPinnedRouteIsDerivedByTheNextTurn(t *testing.T) {
	for _, asleep := range []bool{false, true} {
		t.Run(whetherAsleep(asleep), func(t *testing.T) { aRowThatDoesNotReadOnAPinnedRoute(t, asleep) })
	}
}

func aRowThatDoesNotReadOnAPinnedRoute(t *testing.T, asleep bool) {
	log := fiveRecords(t)
	drop, cleared := uint64(3), 0
	rows := unreadUntilCleared{MemLog: arialog.NewMemLog[[]json.RawMessage](), drop: &drop, cleared: &cleared}
	memory := memoryOfEachTurn(asleep)
	turn := func() (sent string, err error) {
		err = SendWhole(WithSingleAttempt(context.Background()), "aria", memory(), quietBus{}, func(ctx context.Context, _ Bus) error {
			cfg := catchUpTestConfig(log, rows)
			cfg.Context, cfg.Provider = ctx, "test"
			seq, err := RequestRows(cfg)
			if err != nil {
				return err
			}
			raw, err := readBody(ctx, seq, true)
			sent = string(raw)
			return err
		})
		return sent, err
	}
	var lost *RowsLostError
	if _, err := turn(); !errors.As(err, &lost) || cleared != 1 {
		t.Fatalf("the first turn ends with %v after %d clears, want the lost row and one", err, cleared)
	}
	for n, name := range []string{"second", "third"} {
		sent, err := turn()
		if err != nil {
			t.Fatalf("the %s turn: %v", name, err)
		}
		if got := strings.Count(sent, `"role"`); got != 5 || cleared != 1 {
			t.Errorf("the %s turn (%d) sent %d rows with %d clears so far, want 5 and 1", name, n+2, got, cleared)
		}
	}
}

// The owner cancels while the turn waits for its own first body: nothing is
// asked again, so nothing is cleared either.
func TestACancelInTheWaitForTheFirstBodyEndsTheTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := 0
	err := SendWhole(ctx, "aria", nil, quietBus{}, func(attempt context.Context, _ Bus) error {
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

type looksThatDiffer struct {
	*arialog.MemLog[[]json.RawMessage]
	looks *int
}

func (l looksThatDiffer) Extent() (arialog.Extent[[]json.RawMessage], error) {
	e, err := arialog.ExtentOf[[]json.RawMessage](l.MemLog)
	switch *l.looks++; *l.looks {
	case 1:
		e.Meets = false
	case 2:
		e.Rows--
	}
	return e, err
}

// Two looks that see different damage mean that the rows moved between them:
// the turn asks again and is whole, and nothing was cleared for it.
func TestTwoLooksThatDifferAskAgain(t *testing.T) {
	log := fiveRecords(t)
	mem := arialog.NewMemLog[[]json.RawMessage]()
	if _, err := CatchUp(catchUpTestConfig(log, mem)); err != nil {
		t.Fatal(err)
	}
	first := &mem.Read()[0].Payload[0]
	looks, attempts, sent := 0, 0, 0
	err := SendWhole(context.Background(), "aria", nil, quietBus{}, func(ctx context.Context, _ Bus) error {
		attempts++
		cfg := catchUpTestConfig(log, looksThatDiffer{MemLog: mem, looks: &looks})
		cfg.Context, cfg.Provider = ctx, "test"
		seq, err := RequestRows(cfg)
		if err != nil {
			return err
		}
		got, _ := CollectRows(seq)
		sent = len(got)
		return nil
	})
	if err != nil || attempts != 2 || sent != 5 {
		t.Errorf("%d attempts sent %d rows, %v; want 2 and 5", attempts, sent, err)
	}
	if now := mem.Read(); len(now) != 5 || &now[0].Payload[0] != first {
		t.Error("the rows were derived again")
	}
}

type opensLate struct {
	*arialog.MemLog[[]json.RawMessage]
	opens *int
}

var errNotOpened = errors.New("the channel did not open")

func (l opensLate) PeekTail() (arialog.Entry[[]json.RawMessage], bool) {
	if *l.opens++; *l.opens == 1 {
		return arialog.Entry[[]json.RawMessage]{}, false
	}
	return l.MemLog.PeekTail()
}

func (l opensLate) Extent() (arialog.Extent[[]json.RawMessage], error) {
	if *l.opens++; *l.opens == 1 {
		return arialog.Extent[[]json.RawMessage]{}, errNotOpened
	}
	return arialog.ExtentOf[[]json.RawMessage](l.MemLog)
}

// A switch of the model over a channel that does not open at first: that turn
// fails, and no row of the old model goes out, then or later.
func TestAModelSwitchOverAChannelThatOpensLateSendsNoOldRow(t *testing.T) {
	log := fiveRecords(t)
	mem := arialog.NewMemLog[[]json.RawMessage]()
	old := catchUpTestConfig(log, mem)
	old.Fingerprint = "old"
	old.Encode = func(message.Message, form.Snapshot) ([]json.RawMessage, error) {
		return []json.RawMessage{json.RawMessage(`"old model"`)}, nil
	}
	if _, err := CatchUp(old); err != nil {
		t.Fatal(err)
	}
	opens, memory := 0, &RowsMemory{}
	for turn := range 3 {
		appendProjectionMessage(t, log, "new")
		var got []json.RawMessage
		err := SendWhole(context.Background(), "aria", memory, quietBus{}, func(ctx context.Context, _ Bus) error {
			got = nil
			rows := opensLate{MemLog: mem, opens: &opens}
			if _, _, err := ClearStaleTranslationCache(rows, "new"); err != nil {
				return err
			}
			cfg := catchUpTestConfig(log, rows)
			cfg.Context, cfg.Provider, cfg.Fingerprint = ctx, "test", "new"
			seq, err := RequestRows(cfg)
			if err != nil {
				return err
			}
			got, _ = CollectRows(seq)
			return nil
		})
		for _, raw := range got {
			if string(raw) == `"old model"` {
				t.Fatalf("turn %d sent a row of the old model", turn)
			}
		}
		if turn == 0 && !errors.Is(err, errNotOpened) {
			t.Errorf("the turn over the channel that did not open ends with %v", err)
		}
		if turn > 0 && (err != nil || len(got) != log.Len()) {
			t.Errorf("turn %d sent %d rows of %d, %v", turn, len(got), log.Len(), err)
		}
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
			err := SendWhole(ctx, "aria", nil, quietBus{}, func(ctx context.Context, bus Bus) error {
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
		err := SendWhole(ctx, "aria", nil, quietBus{}, func(ctx context.Context, _ Bus) error {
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

type failsOnce struct {
	arialog.Log[[]json.RawMessage]
	peeks   *int
	cleared *int
}

func (l failsOnce) PeekTail() (arialog.Entry[[]json.RawMessage], bool) {
	if *l.peeks++; *l.peeks == 1 {
		return arialog.Entry[[]json.RawMessage]{}, false
	}
	return l.Log.PeekTail()
}

func (l failsOnce) Clear() error { *l.cleared++; return l.Log.Clear() }

type logFailsOnce struct {
	arialog.Log[message.Message]
	reads *int
}

func (l logFailsOnce) TailAfter(lt uint64) ([]arialog.Entry[message.Message], int) {
	if *l.reads++; *l.reads == 1 {
		return nil, 0
	}
	return arialog.TailAfter(l.Log, lt)
}

// One read that fails is no damage: healthy rows are not cleared for it.
func TestOneFailedReadClearsNoRows(t *testing.T) {
	log := fiveRecords(t)
	mem := arialog.NewMemLog[[]json.RawMessage]()
	if _, err := CatchUp(catchUpTestConfig(log, mem)); err != nil {
		t.Fatal(err)
	}
	appendProjectionMessage(t, log, "new")
	peeks, reads, cleared := 0, 0, 0
	rows := failsOnce{Log: mem, peeks: &peeks, cleared: &cleared}

	peeks = 1
	if _, err := CatchUp(catchUpTestConfig(logFailsOnce{Log: log, reads: &reads}, rows)); err == nil {
		t.Error("catch-up went on over a log that did not read")
	}
	if cleared != 0 || mem.Len() != 5 {
		t.Fatalf("cleared %d times, %d rows left of 5, after one failed read of the log", cleared, mem.Len())
	}
	peeks = 0
	stats, err := CatchUp(catchUpTestConfig(logFailsOnce{Log: log, reads: &reads}, rows))
	if err != nil {
		t.Fatal(err)
	}
	if cleared != 0 || stats.Encoded != 1 || mem.Len() != 6 {
		t.Errorf("cleared %d times, encoded %d, %d rows; want 0, 1 and 6 after one failed read of the tail", cleared, stats.Encoded, mem.Len())
	}
}

type firstRecordHides struct {
	*arialog.MemLog[message.Message]
	hides *bool
	scans *int
}

func (l firstRecordHides) Lookup(lt uint64) (arialog.Entry[message.Message], bool) {
	if lt == 1 && *l.hides {
		return arialog.Entry[message.Message]{}, false
	}
	return l.MemLog.Lookup(lt)
}

func (l firstRecordHides) ScanRange(from, to uint64, yield func(arialog.Entry[message.Message]) bool) {
	*l.scans++
	l.MemLog.ScanRange(from, to, yield)
}

// The first record does not read for a while, so the count is short by one
// over healthy rows. Every record that reads has its row: nothing is cleared,
// the request is whole, and the log is walked once and not on every turn.
func TestOneFailedReadOfTheFirstRecordClearsNothing(t *testing.T) {
	mem := arialog.NewMemLog[message.Message]()
	if _, err := mem.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleGenesis}}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		appendProjectionMessage(t, mem, "body "+strconv.Itoa(i))
	}
	hides, scans, drop, cleared := false, 0, uint64(0), 0
	log := firstRecordHides{MemLog: mem, hides: &hides, scans: &scans}
	rows := unreadUntilCleared{MemLog: arialog.NewMemLog[[]json.RawMessage](), drop: &drop, cleared: &cleared}
	memory := &RowsMemory{}
	for _, turn := range []struct {
		name            string
		hides, says     bool
		encoded, sent   int
		scansUntilThere int
	}{
		{"the first turn", false, false, 5, 5, 0},
		{"the record hides", true, false, 0, 5, 1},
		{"it still hides, and there is a new record", true, true, 1, 6, 1},
		{"it reads again", false, true, 1, 7, 1},
	} {
		hides = turn.hides
		if turn.says {
			appendProjectionMessage(t, mem, turn.name)
		}
		encoded, sent := 0, 0
		if err := SendWhole(context.Background(), "aria", memory, quietBus{}, func(ctx context.Context, _ Bus) error {
			cfg := catchUpTestConfig(log, rows)
			inner := cfg.Encode
			cfg.Context, cfg.Provider = ctx, "test"
			cfg.Encode = func(m message.Message, s form.Snapshot) ([]json.RawMessage, error) {
				encoded++
				return inner(m, s)
			}
			seq, err := RequestRows(cfg)
			if err != nil {
				return err
			}
			got, _ := CollectRows(seq)
			sent = len(got)
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", turn.name, err)
		}
		if encoded != turn.encoded || sent != turn.sent || cleared != 0 {
			t.Errorf("%s: encoded %d, sent %d, cleared %d; want %d, %d and 0", turn.name, encoded, sent, cleared, turn.encoded, turn.sent)
		}
		if turn.hides && scans != turn.scansUntilThere {
			t.Errorf("%s: the log was walked %d times, want %d", turn.name, scans, turn.scansUntilThere)
		}
	}
}

// A count that was off by one is known to the brake when the rows are cleared.
// Then the next prompt writes its row first, so the count is off by one again,
// and this time for a row that is missing.
func TestClearedRowsAreNotHeldByTheBrake(t *testing.T) {
	mem := arialog.NewMemLog[message.Message]()
	if _, err := mem.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleGenesis}}); err != nil {
		t.Fatal(err)
	}
	appendProjectionMessage(t, mem, "one")
	hides, scans, memory := false, 0, &RowsMemory{}
	log := firstRecordHides{MemLog: mem, hides: &hides, scans: &scans}
	rows := arialog.NewMemLog[[]json.RawMessage]()
	turn := func(answer error) (sent int, err error) {
		err = SendWhole(WithSingleAttempt(context.Background()), "aria", memory, quietBus{}, func(ctx context.Context, _ Bus) error {
			cfg := catchUpTestConfig(log, rows)
			cfg.Context, cfg.Provider = ctx, "test"
			seq, err := RequestRows(cfg)
			if err != nil {
				return err
			}
			raw, err := readBody(ctx, seq, true)
			if err != nil {
				return err
			}
			sent = strings.Count(string(raw), `"role"`)
			return answer
		})
		return sent, err
	}
	if sent, err := turn(nil); sent != 1 || err != nil {
		t.Fatalf("the first turn sent %d rows, %v", sent, err)
	}
	hides = true
	if _, err := turn(&ThinkingRefused{Err: errBoundElsewhere}); !errors.Is(err, errBoundElsewhere) || rows.Len() != 0 {
		t.Fatalf("the refused turn ends with %v and leaves %d rows", err, rows.Len())
	}
	hides = false
	appendProjectionMessage(t, mem, "two")
	if _, err := rows.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: 3, Payload: []json.RawMessage{json.RawMessage(`{"role":"user"}`)}}); err != nil {
		t.Fatal(err)
	}
	if sent, err := turn(nil); sent != 2 || err != nil {
		t.Errorf("the turn after sent %d rows of 2, %v", sent, err)
	}
}

type newRecordHides struct {
	*arialog.MemLog[message.Message]
	hidden *uint64
}

func (l newRecordHides) TailAfter(lt uint64) (out []arialog.Entry[message.Message], total int) {
	for _, e := range l.Read() {
		if e.LT > lt && e.LT != *l.hidden {
			out = append(out, e)
		}
	}
	return out, l.Len()
}

// A new record that does not read has no row yet. Its absence must not be
// taken for the known difference: once it reads, its row is made good.
func TestOneFailedReadOfANewRecordIsMadeGoodByTheNextTurn(t *testing.T) {
	mem, hidden := fiveRecords(t), uint64(0)
	log := newRecordHides{MemLog: mem, hidden: &hidden}
	rows, memory := arialog.NewMemLog[[]json.RawMessage](), &RowsMemory{}
	turn := func() (sent int) {
		t.Helper()
		if err := SendWhole(context.Background(), "aria", memory, quietBus{}, func(ctx context.Context, _ Bus) error {
			cfg := catchUpTestConfig(log, rows)
			cfg.Context, cfg.Provider = ctx, "test"
			seq, err := RequestRows(cfg)
			if err != nil {
				return err
			}
			got, _ := CollectRows(seq)
			sent = len(got)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return sent
	}
	turn()
	appendProjectionMessage(t, mem, "hidden for one turn")
	appendProjectionMessage(t, mem, "there")
	hidden = 6
	turn()
	hidden = 0
	if sent := turn(); sent != 7 {
		t.Errorf("once the record reads, the turn sends %d rows of 7", sent)
	}
}

// A count that was off for one turn leaves nothing behind: both requests carry
// every row.
func TestACountOffForOneTurnChangesNoRequest(t *testing.T) {
	log := fiveRecords(t)
	mem := arialog.NewMemLog[[]json.RawMessage]()
	memory := &RowsMemory{}
	for turn, by := range []int{-1, 0, 0} {
		appendProjectionMessage(t, log, "body")
		var sent int
		if err := SendWhole(context.Background(), "aria", memory, quietBus{}, func(ctx context.Context, _ Bus) error {
			cfg := catchUpTestConfig(log, miscounted{MemLog: mem, by: by})
			cfg.Context, cfg.Provider = ctx, "test"
			seq, err := RequestRows(cfg)
			if err != nil {
				return err
			}
			rows, _ := CollectRows(seq)
			sent = len(rows)
			return nil
		}); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if want := log.Len(); sent != want {
			t.Errorf("turn %d, count off by %d: sent %d rows, want %d", turn, by, sent, want)
		}
	}
}

type miscounted struct {
	*arialog.MemLog[[]json.RawMessage]
	by int
}

func (l miscounted) Len() int { return l.MemLog.Len() + l.by }

// A count that a rebuild does not put right costs one rebuild for each time
// the figaro is awake, not one a turn.
func TestACountThatStaysWrongIsRebuiltOnce(t *testing.T) {
	for _, asleep := range []bool{false, true} {
		t.Run(whetherAsleep(asleep), func(t *testing.T) {
			log := arialog.NewMemLog[message.Message]()
			rows := miscounted{MemLog: arialog.NewMemLog[[]json.RawMessage](), by: 2}
			memory := memoryOfEachTurn(asleep)
			var rebuilt int
			for turn := range 4 {
				appendProjectionMessage(t, log, "body "+strconv.Itoa(turn))
				cfg := catchUpTestConfig(log, rows)
				cfg.Context, cfg.Provider = attemptContext(memory()), "test"
				stats, err := CatchUp(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if stats.RepairedAt != 0 {
					rebuilt++
				}
				if got := rows.MemLog.Len(); got != turn+1 {
					t.Fatalf("turn %d: %d rows, want %d", turn, got, turn+1)
				}
			}
			if want := map[bool]int{false: 1, true: 4}[asleep]; rebuilt != want {
				t.Fatalf("rebuilt %d times over four turns, want %d", rebuilt, want)
			}
		})
	}
}

// Two figaros on the same channel, off by the same number: the brake of the
// one does not stop the rebuild of the other.
func TestTheBrakeOfOneFigaroDoesNotHoldAnother(t *testing.T) {
	for _, figaro := range []string{"one", "two"} {
		memory := &RowsMemory{}
		log, rows := fiveRecords(t), miscounted{MemLog: arialog.NewMemLog[[]json.RawMessage](), by: 2}
		for turn, want := range []bool{true, false} {
			var stats CatchUpStats
			if err := SendWhole(context.Background(), figaro, memory, quietBus{}, func(ctx context.Context, _ Bus) (err error) {
				cfg := catchUpTestConfig(log, rows)
				cfg.Context, cfg.Provider = ctx, "test"
				stats, err = CatchUp(cfg)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if rebuilt := stats.RepairedAt != 0; rebuilt != want {
				t.Errorf("figaro %s, turn %d: rebuilt %v, want %v", figaro, turn+1, rebuilt, want)
			}
		}
	}
}

// The brake holds for one difference only, and a right count releases it: the
// same damage later is healed again.
func TestARightCountReleasesTheBrake(t *testing.T) {
	log := arialog.NewMemLog[message.Message]()
	mem := arialog.NewMemLog[[]json.RawMessage]()
	ctx := attemptContext(&RowsMemory{})
	turn := func(by int) bool {
		t.Helper()
		appendProjectionMessage(t, log, "body")
		cfg := catchUpTestConfig(log, miscounted{MemLog: mem, by: by})
		cfg.Context, cfg.Provider = ctx, "test"
		stats, err := CatchUp(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return stats.RepairedAt != 0
	}
	for i, step := range []struct {
		by      int
		rebuilt bool
	}{{0, false}, {2, true}, {2, false}, {3, true}, {3, false}, {0, false}, {3, true}} {
		if got := turn(step.by); got != step.rebuilt {
			t.Errorf("turn %d, off by %d: rebuilt %v, want %v", i, step.by, got, step.rebuilt)
		}
	}
}

type readCounter struct {
	arialog.Log[[]json.RawMessage]
	rows *int
}

func (c readCounter) count(n int) { *c.rows += n }

func (c readCounter) Read() []arialog.Entry[[]json.RawMessage] {
	out := c.Log.Read()
	c.count(len(out))
	return out
}

func (c readCounter) ReadFrom(lt uint64, n int) []arialog.Entry[[]json.RawMessage] {
	out := c.Log.ReadFrom(lt, n)
	c.count(len(out))
	return out
}

func (c readCounter) ReadPage(from, before uint64, n int) ([]arialog.Entry[[]json.RawMessage], int) {
	out, total := c.Log.ReadPage(from, before, n)
	c.count(len(out))
	return out, total
}

func (c readCounter) Lookup(lt uint64) (arialog.Entry[[]json.RawMessage], bool) {
	c.count(1)
	return c.Log.Lookup(lt)
}

func (c readCounter) PeekTail() (arialog.Entry[[]json.RawMessage], bool) {
	c.count(1)
	return c.Log.PeekTail()
}

func (c readCounter) ScanRange(from, to uint64, yield func(arialog.Entry[[]json.RawMessage]) bool) {
	arialog.Scan(c.Log, from, to, func(e arialog.Entry[[]json.RawMessage]) bool {
		c.count(1)
		return yield(e)
	})
}

func (c readCounter) TailAfter(lt uint64) ([]arialog.Entry[[]json.RawMessage], int) {
	out, total := arialog.TailAfter(c.Log, lt)
	c.count(len(out))
	return out, total
}

func (c readCounter) AppendBatch(rows []arialog.Entry[[]json.RawMessage]) ([]arialog.Entry[[]json.RawMessage], error) {
	return arialog.AppendBatch(c.Log, rows)
}

func (c readCounter) HidesOwnRows() bool { return arialog.ViewHidesOwnRows(c.Log) }

func (c readCounter) Extent() (arialog.Extent[[]json.RawMessage], error) {
	c.count(1)
	return arialog.ExtentOf(c.Log)
}

func birthMark(tb testing.TB) message.Patch {
	tb.Helper()
	return form.Build(form.Snapshot{}, map[string]json.RawMessage{"mark": json.RawMessage(`"m"`)}, nil)
}

// A healthy turn reads the same few rows of a fork whether it has a hundred
// records or ten thousand. The two rows read at each seam are not in the
// count: the store reads them itself, two for each fork in the chain.
func TestAHealthyTurnReadsAsManyRowsOfTenThousandAsOfAHundred(t *testing.T) {
	reads := func(n int) int {
		be := store.NewTestBackend(t)
		parent, _, err := be.ForkWith("", 0, birthMark(t))
		if err != nil {
			t.Fatal(err)
		}
		say := func(aria, text string) {
			ir, err := be.OpenFigIR(aria)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ir.Append(arialog.Entry[message.Message]{Payload: message.Message{
				Role: message.RoleInput, Content: []message.Content{message.TextContent(text)},
			}}); err != nil {
				t.Fatal(err)
			}
		}
		var counted int
		turn := func(aria string) CatchUpStats {
			ir, err := be.OpenFigIR(aria)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := be.OpenTranslator(aria, "anthropic")
			if err != nil {
				t.Fatal(err)
			}
			counted = 0
			stats, err := CatchUp(catchUpTestConfig(ir, readCounter{Log: rows, rows: &counted}))
			if err != nil {
				t.Fatal(err)
			}
			return stats
		}
		for i := range n - 1 {
			say(parent, "p"+strconv.Itoa(i))
		}
		turn(parent)
		fork, _, err := be.ForkWith(parent, 0, birthMark(t))
		if err != nil {
			t.Fatal(err)
		}
		say(fork, "first")
		turn(fork)
		say(fork, "second")
		if stats := turn(fork); stats.Encoded != 1 || stats.RepairedAt != 0 {
			t.Fatalf("n=%d: encoded=%d repaired=%d on a healthy fork", n, stats.Encoded, stats.RepairedAt)
		}
		return counted
	}
	small, large := reads(100), reads(10_000)
	t.Logf("rows read by one healthy turn of a fork: %d of 100, %d of 10000", small, large)
	if large != small || large > 16 {
		t.Fatalf("a healthy turn read %d rows of 100 and %d of 10000, want the same and at most 16", small, large)
	}
}
