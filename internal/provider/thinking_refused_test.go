package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

var errBoundElsewhere = errors.New("bound to a different conversation")

type clearsCounted struct {
	*arialog.MemLog[[]json.RawMessage]
	clears *int
	fails  int
}

func (l *clearsCounted) Clear() error {
	if l.fails > 0 {
		l.fails--
		return errors.New("the channel cut timed out")
	}
	*l.clears++
	return l.MemLog.Clear()
}

// Thinking that is refused stands in rows of an earlier answer: a figaro that
// is refused has rows.
func rowsBeforeTheTurn(t *testing.T, log arialog.Log[message.Message]) *arialog.MemLog[[]json.RawMessage] {
	t.Helper()
	rows := arialog.NewMemLog[[]json.RawMessage]()
	if _, err := CatchUp(catchUpTestConfig(log, rows)); err != nil {
		t.Fatal(err)
	}
	return rows
}

// How often a request goes out, how often the rows are cleared, and what the
// owner reads, when the provider refuses the thinking of earlier answers.
func TestWhatARefusalOfTheThinkingDoes(t *testing.T) {
	const refused, lost, ok, other = "refused", "lost", "ok", "other"
	for _, tc := range []struct {
		name    string
		newborn bool
		pinned  bool
		speaks  bool
		cancels bool
		answers []string
		clears  int
		says    string
	}{
		{name: "once", answers: []string{refused, ok}, clears: 1},
		{name: "again without the thinking", answers: []string{refused, refused}, clears: 1, says: refusedWayOut},
		{name: "after a lost row", answers: []string{lost, refused, ok}, clears: 1},
		{name: "after two lost rows", answers: []string{lost, lost, refused}, clears: 1, says: refusedWayOut},
		{name: "then a lost row", answers: []string{refused, lost}, clears: 1, says: "a translation row"},
		{name: "then another refusal", answers: []string{refused, other}, clears: 1, says: "HTTP 429"},
		{name: "another refusal", answers: []string{other}, says: "HTTP 429"},
		{name: "after a part of the answer", speaks: true, answers: []string{refused}, clears: 1, says: refusedAskAgain},
		{name: "after a cancel", cancels: true, answers: []string{refused}, says: context.Canceled.Error()},
		{name: "on a pinned route", pinned: true, answers: []string{refused}, clears: 1, says: refusedAskAgain},
		{name: "after a cancel on a pinned route", pinned: true, cancels: true, answers: []string{refused}, says: context.Canceled.Error()},
		{name: "a row that is lost on a pinned route", pinned: true, answers: []string{lost}, clears: 1, says: "a translation row"},
		{name: "of rows that were all derived for this request", newborn: true, answers: []string{refused}, says: refusedWayOut},
		{name: "the same on a pinned route", newborn: true, pinned: true, answers: []string{refused}, says: refusedWayOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.pinned {
				ctx = WithSingleAttempt(ctx)
			}
			log, clears, sent := fiveRecords(t), 0, 0
			rows := &clearsCounted{MemLog: arialog.NewMemLog[[]json.RawMessage](), clears: &clears}
			if !tc.newborn {
				rows.MemLog = rowsBeforeTheTurn(t, log)
			}
			memory := &RowsMemory{}
			turn := func(answers []string) error {
				sent = 0
				return SendWhole(ctx, "aria", memory, quietBus{}, func(ctx context.Context, bus Bus) error {
					sent++
					cfg := catchUpTestConfig(log, rows)
					cfg.Context, cfg.Provider, cfg.Channel = ctx, "test", "channel"
					seq, err := RequestRows(cfg)
					if err != nil {
						return err
					}
					if _, err := readBody(ctx, seq, true); err != nil {
						return err
					}
					if sent > len(answers) {
						t.Fatalf("request %d, want %d", sent, len(answers))
					}
					switch answers[sent-1] {
					case refused:
						if tc.speaks {
							bus.PushDelta(message.TextContent("early"))
						}
						if tc.cancels {
							cancel()
						}
						return fmt.Errorf("wrapped: %w", &ThinkingRefused{Err: errBoundElsewhere})
					case lost:
						return loseRow(cfg, 2)
					case other:
						return errors.New("HTTP 429")
					}
					return nil
				})
			}
			err := turn(tc.answers)
			if sent != len(tc.answers) || clears != tc.clears {
				t.Errorf("%d requests and %d clears, want %d and %d", sent, clears, len(tc.answers), tc.clears)
			}
			if tc.says == "" && err != nil || tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)) {
				t.Errorf("the turn ends with %v, want %q", err, tc.says)
			}
			if tc.cancels {
				return
			}
			if last := tc.answers[len(tc.answers)-1]; last == refused && !errors.Is(err, errBoundElsewhere) {
				t.Errorf("the provider's words are gone: %v", err)
			}
			for range 2 {
				if err := turn([]string{ok}); err != nil {
					t.Fatalf("a later turn: %v", err)
				}
			}
			if clears != tc.clears {
				t.Errorf("%d clears after two more turns, want %d", clears, tc.clears)
			}
		})
	}
}

// What the owner reads, turn by turn, from a figaro whose rows hold thinking
// that the provider refuses. Nothing is remembered from one turn to the next:
// the rows are gone from disk, or the next refusal clears them.
func TestARefusedFigaroIsHealedByTheTurnsAfter(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pinned     bool
		clearFails int
		always     bool
		turns      []string
		requests   []int
		clears     int
	}{
		{"a pinned route that refuses twice names the way out", true, 0, true, []string{refusedAskAgain, refusedWayOut}, []int{1, 1}, 1},
		{"a pinned route that refuses once", true, 0, false, []string{refusedAskAgain, "", ""}, []int{1, 1, 1}, 1},
		{"the Clear fails once", false, 1, false, []string{"the channel cut timed out", "", ""}, []int{1, 2, 1}, 1},
		{"the Clear fails once on a pinned route", true, 1, false, []string{"could not be dropped this time", refusedAskAgain, ""}, []int{1, 1, 1}, 1},
	} {
		for _, asleep := range []bool{false, true} {
			t.Run(tc.name+", "+whetherAsleep(asleep), func(t *testing.T) {
				ctx := context.Background()
				if tc.pinned {
					ctx = WithSingleAttempt(ctx)
				}
				log, memory, clears := fiveRecords(t), memoryOfEachTurn(asleep), 0
				rows := &clearsCounted{MemLog: rowsBeforeTheTurn(t, log), clears: &clears, fails: tc.clearFails}
				for n, says := range tc.turns {
					sent := 0
					err := SendWhole(ctx, "aria", memory(), quietBus{}, func(ctx context.Context, _ Bus) error {
						cfg := catchUpTestConfig(log, rows)
						cfg.Context, cfg.Provider, cfg.Channel = ctx, "test", "channel"
						seq, err := RequestRows(cfg)
						if err != nil {
							return err
						}
						sent++
						if _, err := readBody(ctx, seq, true); err != nil {
							return err
						}
						if tc.always || clears == 0 {
							return &ThinkingRefused{Err: errBoundElsewhere}
						}
						return nil
					})
					if says == "" && err != nil || says != "" && (err == nil || !strings.Contains(err.Error(), says)) {
						t.Errorf("turn %d ends with %v, want %q", n+1, err, says)
					}
					if sent != tc.requests[n] {
						t.Errorf("turn %d sent %d requests, want %d", n+1, sent, tc.requests[n])
					}
				}
				if clears != tc.clears {
					t.Errorf("%d clears, want %d", clears, tc.clears)
				}
			})
		}
	}
}

// The 400 can come while the body is still written. The rows are cleared only
// when nobody reads them any more.
func TestTheRefusedBodyIsDoneBeforeTheRowsAreCleared(t *testing.T) {
	attempts, reading := 0, make(chan struct{})
	done := false
	err := SendWhole(context.Background(), "aria", nil, quietBus{}, func(ctx context.Context, _ Bus) error {
		if attempts++; attempts == 2 {
			if !done {
				t.Error("the second attempt began while the first body was still written")
			}
			return nil
		}
		body, err := NewRequestBody(func(w io.Writer) error {
			close(reading)
			<-ctx.Done()
			time.Sleep(20 * time.Millisecond)
			done = true
			return nil
		}, true)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
		if err != nil {
			return err
		}
		body.Attach(req)
		<-reading
		return &ThinkingRefused{Err: errBoundElsewhere}
	})
	if err != nil || attempts != 2 {
		t.Errorf("%d attempts, %v; want 2 and no error", attempts, err)
	}
}

type clearsWatched struct {
	*arialog.MemLog[[]json.RawMessage]
	clear func()
}

func (l clearsWatched) Clear() error { l.clear(); return l.MemLog.Clear() }

// On a pinned route the turn clears the rows itself before it fails: after its
// own body has ended, and not at all if the owner cancels in that wait.
func TestAPinnedTurnClearsNoRowsUnderItsOwnBody(t *testing.T) {
	for _, tc := range []struct {
		name          string
		lost, cancels bool
		clears        int
	}{
		{"refused", false, false, 1},
		{"refused, and a cancel in the wait", false, true, 0},
		{"a lost row", true, false, 1},
		{"a lost row, and a cancel in the wait", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(WithSingleAttempt(context.Background()))
			defer cancel()
			log, ended, clears := fiveRecords(t), false, 0
			rows := clearsWatched{MemLog: rowsBeforeTheTurn(t, log), clear: func() {
				if clears++; !ended {
					t.Error("the rows were cleared while the body was still written")
				}
			}}
			err := SendWhole(ctx, "aria", nil, quietBus{}, func(ctx context.Context, _ Bus) error {
				cfg := catchUpTestConfig(log, rows)
				cfg.Context, cfg.Provider = ctx, "test"
				if _, err := RequestRows(cfg); err != nil {
					return err
				}
				reading := make(chan struct{})
				body, err := NewRequestBody(func(io.Writer) error {
					close(reading)
					<-ctx.Done()
					time.Sleep(20 * time.Millisecond)
					if tc.cancels {
						cancel()
					}
					ended = true
					return nil
				}, true)
				if err != nil {
					return err
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
				if err != nil {
					return err
				}
				body.Attach(req)
				<-reading
				if tc.lost {
					return loseRow(cfg, 2)
				}
				return &ThinkingRefused{Err: errBoundElsewhere}
			})
			if err == nil || errors.Is(err, context.Canceled) != tc.cancels {
				t.Errorf("the turn ends with %v, cancelled: %v", err, tc.cancels)
			}
			if clears != tc.clears {
				t.Errorf("%d clears, want %d", clears, tc.clears)
			}
		})
	}
}

func TestTheLogCountsTheRefusalsOfOneFigaro(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	memories := map[string]*RowsMemory{"often": {}, "once": {}}
	for _, aria := range []string{"often", "often", "once", "often"} {
		attempts := 0
		if err := SendWhole(context.Background(), aria, memories[aria], quietBus{}, func(context.Context, Bus) error {
			if attempts++; attempts == 1 {
				return &ThinkingRefused{Err: errBoundElsewhere}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for aria, want := range map[string]int{"often": 3, "once": 1} {
		if n := strings.Count(logged.String(), "aria="+aria+" "); n != want || !strings.Contains(logged.String(), fmt.Sprintf("aria=%s refusals=%d ", aria, want)) {
			t.Errorf("%d lines for a figaro refused %d times:\n%s", n, want, logged.String())
		}
	}
}
