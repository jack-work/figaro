package provider_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

type rowsRig struct {
	t        *testing.T
	dir      string
	be       *store.XwalBackend
	encoded  int
	attempts int
	memories map[string]*provider.RowsMemory
}

func newRowsRig(t *testing.T) *rowsRig {
	t.Helper()
	r := &rowsRig{t: t, dir: t.TempDir()}
	r.open()
	t.Cleanup(func() { _ = r.be.Close() })
	return r
}

func (r *rowsRig) open() {
	r.t.Helper()
	be, err := store.NewXwalBackend(r.dir, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	r.be = be
	r.memories = map[string]*provider.RowsMemory{}
}

func (r *rowsRig) memory(aria string) *provider.RowsMemory {
	if r.memories[aria] == nil {
		r.memories[aria] = &provider.RowsMemory{}
	}
	return r.memories[aria]
}

func (r *rowsRig) restarted() {
	r.t.Helper()
	if err := r.be.Close(); err != nil {
		r.t.Fatal(err)
	}
	r.open()
}

func (r *rowsRig) born(parent, name string) string {
	r.t.Helper()
	raw, _ := json.Marshal(name)
	id, _, err := r.be.ForkWith(parent, 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{"aria_id": raw}, nil))
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rowsRig) ir(aria string) arialog.Log[message.Message] {
	r.t.Helper()
	log, err := r.be.OpenFigIR(aria)
	if err != nil {
		r.t.Fatal(err)
	}
	return log
}

func (r *rowsRig) says(aria string, texts ...string) {
	r.t.Helper()
	for _, text := range texts {
		if _, err := r.ir(aria).Append(arialog.Entry[message.Message]{Payload: message.Message{
			Role: message.RoleInput, Content: []message.Content{message.TextContent(text)},
		}}); err != nil {
			r.t.Fatal(err)
		}
	}
}

func textOf(m message.Message) string {
	if len(m.Content) == 0 {
		return ""
	}
	return m.Content[0].Text
}

func (r *rowsRig) history(aria string) []string {
	r.t.Helper()
	var out []string
	for _, e := range r.ir(aria).Read() {
		if e.Payload.Role != message.RoleGenesis {
			out = append(out, textOf(e.Payload))
		}
	}
	return out
}

// asks is the order every provider keeps for one turn: clear rows of another
// fingerprint, catch up, read the rows for the request. stopAfter < 0 lets
// the catch-up finish; otherwise the turn is cancelled after that many rows.
func (r *rowsRig) asks(aria, model string, stopAfter int) ([]string, error) {
	r.t.Helper()
	return r.asksWhile(aria, model, stopAfter, nil)
}

type deafBus struct{}

func (deafBus) PushDelta(message.Content)                              {}
func (deafBus) PushFigaro(message.Message, ...provider.AssistantCache) {}
func (deafBus) PushToolInvokeStart(string, string)                     {}
func (deafBus) PushToolInvokeDelta(string, string)                     {}
func (deafBus) PushToolReady(message.Content)                          {}
func (deafBus) PushMessageEnd(string)                                  {}

func (r *rowsRig) config(ctx context.Context, aria, model string, encoding func()) provider.CatchUpConfig {
	r.t.Helper()
	return provider.CatchUpConfig{
		Context: ctx, Log: r.ir(aria), Translator: r.rows(aria), Fingerprint: model, Provider: "responses",
		Encode: func(m message.Message, _ form.Snapshot) ([]json.RawMessage, error) {
			r.encoded++
			if encoding != nil {
				encoding()
			}
			raw, err := json.Marshal(textOf(m))
			return []json.RawMessage{raw}, err
		},
	}
}

func (r *rowsRig) asksWhile(aria, model string, stopAfter int, between func()) ([]string, error) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if stopAfter == 0 {
		cancel()
	}
	r.encoded, r.attempts = 0, 0
	var out []string
	err := provider.SendWhole(ctx, aria, r.memory(aria), deafBus{}, func(ctx context.Context, _ provider.Bus) error {
		r.attempts++
		out = nil
		if _, _, err := provider.ClearStaleTranslationCache(r.rows(aria), model); err != nil {
			return err
		}
		seq, err := provider.RequestRows(r.config(ctx, aria, model, func() {
			if r.encoded == stopAfter {
				cancel()
			}
		}))
		if err != nil {
			return err
		}
		if between != nil && r.attempts == 1 {
			between()
		}
		raws, _ := provider.CollectRows(seq)
		for _, raw := range raws {
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return err
			}
			out = append(out, text)
		}
		return nil
	})
	return out, err
}

func (r *rowsRig) wantOwnHistory(aria, model, when string) {
	r.t.Helper()
	got, err := r.asks(aria, model, -1)
	if err != nil {
		r.t.Errorf("%s: the turn fails: %v", when, err)
		return
	}
	r.t.Logf("%s: sent %v", when, got)
	if want := r.history(aria); !slices.Equal(got, want) {
		r.t.Errorf("%s: the request is not the aria's history\n sent %v\n want %v", when, got, want)
	}
}

func numbered(prefix string, n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("%s%d", prefix, i+1))
	}
	return out
}

// A fork reads its inherited translation rows live from its parent. Whatever
// the parent does to its own rows, the fork's request is the fork's history.
func TestAForksRequestIsItsOwnHistoryWhateverItsParentsRowsDo(t *testing.T) {
	setup := func(t *testing.T, forkHasRows bool) (*rowsRig, string, string) {
		r := newRowsRig(t)
		parent := r.born("", "parent")
		r.says(parent, numbered("p", 4)...)
		r.wantOwnHistory(parent, "a", "the parent's first turn")
		fork := r.born(parent, "fork")
		if forkHasRows {
			r.says(fork, "f1")
			r.wantOwnHistory(fork, "a", "the fork's first turn")
		}
		r.says(parent, "p5", "p6")
		return r, parent, fork
	}
	stopped := func(t *testing.T, r *rowsRig, parent string, after int) {
		t.Helper()
		if _, err := r.asks(parent, "b", after); err == nil {
			t.Fatal("the parent's catch-up was meant to be stopped")
		}
	}
	for _, own := range []bool{false, true} {
		who := map[bool]string{false: "a fork without rows", true: "a fork with rows"}[own]
		t.Run(who+", the parent rebuilt all its rows", func(t *testing.T) {
			r, parent, fork := setup(t, own)
			r.wantOwnHistory(parent, "b", "the parent on its new model")
			r.says(fork, "f2")
			r.wantOwnHistory(fork, "a", "the fork's next turn")
		})
		t.Run(who+", the parent was stopped before its first row", func(t *testing.T) {
			r, parent, fork := setup(t, own)
			stopped(t, r, parent, 0)
			r.says(fork, "f2")
			r.wantOwnHistory(fork, "a", "the fork's next turn")
			r.wantOwnHistory(parent, "b", "the parent resumed")
			r.says(fork, "f3")
			r.wantOwnHistory(fork, "a", "the fork's turn after that")
		})
		t.Run(who+", the parent was stopped after two rows", func(t *testing.T) {
			r, parent, fork := setup(t, own)
			stopped(t, r, parent, 2)
			r.says(fork, "f2")
			r.wantOwnHistory(fork, "a", "the fork's next turn")
			r.wantOwnHistory(parent, "b", "the parent resumed")
			r.says(fork, "f3")
			r.wantOwnHistory(fork, "a", "the fork's turn after that")
		})
	}
}

// Three generations, and the one above both clears: the last fork derives its
// own rows while the top is empty. It must send all of them, then and after
// the generation above is whole again.
func TestAForksRequestIsItsOwnHistoryWhileTheTopOfThreeIsEmpty(t *testing.T) {
	for _, resumes := range []string{"parent", "middle"} {
		t.Run("the "+resumes+" resumes", func(t *testing.T) {
			r := newRowsRig(t)
			parent := r.born("", "parent")
			r.says(parent, numbered("p", 4)...)
			r.wantOwnHistory(parent, "a", "the parent's first turn")
			middle := r.born(parent, "middle")
			r.says(middle, "m1")
			r.wantOwnHistory(middle, "a", "the middle's first turn")
			leaf := r.born(middle, "leaf")
			r.says(leaf, "l1")
			r.wantOwnHistory(leaf, "a", "the leaf's first turn")

			if _, err := r.asks(parent, "b", 0); err == nil {
				t.Fatal("the parent's catch-up was meant to be stopped")
			}
			r.says(leaf, "l2")
			r.wantOwnHistory(leaf, "a", "the leaf asks while the top is empty")
			r.restarted()
			r.says(leaf, "l2b")
			r.wantOwnHistory(leaf, "a", "the leaf asks after a restart, the top still empty")
			if r.encoded != 1 {
				t.Errorf("after the restart the leaf encoded %d records, want its own 1", r.encoded)
			}
			above := map[string]string{"parent": parent, "middle": middle}[resumes]
			r.wantOwnHistory(above, "b", "the "+resumes+" resumes")
			r.says(leaf, "l3")
			r.wantOwnHistory(leaf, "a", "the leaf's turn after that")
			if r.encoded != 1 {
				t.Errorf("the leaf's turn after that encoded %d records, want its own 1", r.encoded)
			}
		})
	}
}

// The same fault, one generation on: a fork whose rows were written twice has
// a fork of its own, says more, and rebuilds its rows.
func TestAForksRequestNeverHoldsWhatItsParentSaidAfterTheFork(t *testing.T) {
	r := newRowsRig(t)
	parent := r.born("", "parent")
	r.says(parent, numbered("p", 4)...)
	r.wantOwnHistory(parent, "a", "the parent's first turn")
	middle := r.born(parent, "middle")
	if _, err := r.asks(parent, "b", 0); err == nil {
		t.Fatal("the parent's catch-up was meant to be stopped")
	}
	r.says(middle, "m1")
	_, _ = r.asks(middle, "a", -1)
	_, _ = r.asks(parent, "b", -1)

	leaf := r.born(middle, "leaf")
	r.says(leaf, "l1")
	_, _ = r.asks(leaf, "a", -1)
	r.says(middle, numbered("LATER", 8)...)
	_, _ = r.asks(middle, "b", -1)
	r.says(leaf, "l2")
	got, err := r.asks(leaf, "a", -1)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sent %v, history %v", got, r.history(leaf))
	for _, text := range got {
		if strings.HasPrefix(text, "LATER") {
			t.Errorf("the leaf's request holds what its parent said after the fork: %v", got)
			break
		}
	}
}

func (r *rowsRig) rows(aria string) arialog.Log[[]json.RawMessage] {
	r.t.Helper()
	rows, err := r.be.OpenTranslator(aria, "responses")
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *rowsRig) plant(aria string, records ...uint64) {
	r.t.Helper()
	ir := r.ir(aria)
	for _, lt := range records {
		e, ok := ir.Lookup(lt)
		if !ok {
			r.t.Fatalf("no record %d in %s", lt, aria)
		}
		raw, _ := json.Marshal(textOf(e.Payload))
		hash, err := arialog.FigaroHash(e.Payload)
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.rows(aria).Append(arialog.Entry[[]json.RawMessage]{
			FigaroLT: lt, Payload: []json.RawMessage{raw}, Fingerprint: "a", FigaroHash: hash,
		}); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rowsRig) records(aria string) []uint64 {
	r.t.Helper()
	var lts []uint64
	for _, e := range r.ir(aria).Read() {
		if e.Payload.Role != message.RoleGenesis {
			lts = append(lts, e.LT)
		}
	}
	return lts
}

func (r *rowsRig) translatedPair() (parent, fork string) {
	r.t.Helper()
	parent = r.born("", "parent")
	r.says(parent, numbered("p", 4)...)
	r.wantOwnHistory(parent, "a", "the parent's first turn")
	fork = r.born(parent, "fork")
	r.says(fork, "f1")
	r.wantOwnHistory(fork, "a", "the fork's first turn")
	r.says(parent, "p5", "p6")
	return parent, fork
}

// Damage already on disk is healed by the first turn that meets it, and the
// turn after that rebuilds nothing.
func TestPlantedRowDamageIsHealedInOneTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(r *rowsRig, parent, fork string)
	}{
		{"the fork's history is there twice", func(r *rowsRig, parent, fork string) {
			for _, aria := range []string{parent, fork} {
				if err := r.rows(aria).Clear(); err != nil {
					r.t.Fatal(err)
				}
			}
			r.plant(fork, r.records(fork)...)
			tail := r.records(fork)[len(r.records(fork))-1]
			r.plant(fork, tail, tail, tail)
		}},
		{"the parent's rows end below the fork", func(r *rowsRig, parent, _ string) {
			if err := r.rows(parent).TruncateFrom(3); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"the parent's rows are gone", func(r *rowsRig, parent, _ string) {
			if err := r.rows(parent).Clear(); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"the inherited rows are of later records", func(r *rowsRig, parent, _ string) {
			if err := r.rows(parent).Clear(); err != nil {
				r.t.Fatal(err)
			}
			r.plant(parent, r.records(parent)[2:]...)
		}},
		{"a row is missing in the fork's own part", func(r *rowsRig, _, fork string) {
			r.says(fork, "f2", "f3")
			lts := r.records(fork)
			r.plant(fork, lts[len(lts)-1])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRowsRig(t)
			parent, fork := r.translatedPair()
			tc.plant(r, parent, fork)
			r.says(fork, "after")
			r.wantOwnHistory(fork, "a", "the turn that meets the damage")
			if r.encoded < 2 {
				t.Errorf("the turn encoded %d records: the damage was not there or not seen", r.encoded)
			}
			r.says(fork, "and after that")
			r.wantOwnHistory(fork, "a", "the turn after")
			if r.encoded != 1 {
				t.Errorf("the turn after encoded %d records, want its own 1", r.encoded)
			}
		})
	}
}

func TestAForkOfAHealedForkSendsItsOwnHistory(t *testing.T) {
	r := newRowsRig(t)
	parent, fork := r.translatedPair()
	if err := r.rows(parent).Clear(); err != nil {
		t.Fatal(err)
	}
	r.says(fork, "f2")
	r.wantOwnHistory(fork, "a", "the fork is healed")
	leaf := r.born(fork, "leaf")
	r.wantOwnHistory(parent, "b", "the parent on another model")
	r.says(fork, numbered("later", 5)...)
	r.wantOwnHistory(fork, "a", "the healed fork goes on")
	for i, own := range []int{2, 1} {
		r.says(leaf, fmt.Sprintf("l%d", i+1))
		r.wantOwnHistory(leaf, "a", "the fork of the healed fork")
		if r.encoded != own {
			t.Errorf("turn %d of the leaf encoded %d records, want its own %d: it inherits healthy rows", i+1, r.encoded, own)
		}
	}
}

func TestAHealthyForkRebuildsNothing(t *testing.T) {
	r := newRowsRig(t)
	parent, fork := r.translatedPair()
	for i := range 3 {
		r.says(parent, fmt.Sprintf("p%d", 7+i))
		r.wantOwnHistory(parent, "a", "the parent goes on")
		r.says(fork, fmt.Sprintf("f%d", 2+i))
		r.wantOwnHistory(fork, "a", "the fork goes on")
		if r.encoded != 1 {
			t.Errorf("turn %d encoded %d records, want 1", i+1, r.encoded)
		}
	}
}

// Between the check and the read the parent can still clear: the same turn
// catches up again and sends the whole history.
func TestRowsThatVanishBeforeTheyAreReadAreBroughtBackInTheSameTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		gone func(parent arialog.Log[[]json.RawMessage]) error
	}{
		{"all of the parent's", func(rows arialog.Log[[]json.RawMessage]) error { return rows.Clear() }},
		{"the parent's last inherited ones", func(rows arialog.Log[[]json.RawMessage]) error { return rows.TruncateFrom(3) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRowsRig(t)
			parent, fork := r.translatedPair()
			r.says(fork, "f2")
			got, err := r.asksWhile(fork, "a", -1, func() {
				if err := tc.gone(r.rows(parent)); err != nil {
					t.Fatal(err)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := r.history(fork); !slices.Equal(got, want) {
				t.Errorf("sent %v, want %v", got, want)
			}
			if r.attempts != 2 {
				t.Errorf("asked %d times, want 2", r.attempts)
			}
		})
	}
}

// The parent clears while the fork repairs a hole of its own: neither that
// turn nor the next may leave without the inherited history.
func TestAParentThatClearsInsideItsForksRepairTakesNothingFromTheRequest(t *testing.T) {
	r := newRowsRig(t)
	parent, fork := r.translatedPair()
	r.says(fork, "f2", "f3")
	lts := r.records(fork)
	r.plant(fork, lts[len(lts)-1])
	r.says(fork, "f4")

	cleared := false
	var got []string
	err := provider.SendWhole(context.Background(), fork, r.memory(fork), deafBus{}, func(ctx context.Context, _ provider.Bus) error {
		got = nil
		seq, err := provider.RequestRows(r.config(ctx, fork, "a", func() {
			if !cleared {
				cleared = true
				if err := r.rows(parent).Clear(); err != nil {
					t.Error(err)
				}
			}
		}))
		if err != nil {
			return err
		}
		raws, _ := provider.CollectRows(seq)
		for _, raw := range raws {
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return err
			}
			got = append(got, text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := r.history(fork); !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
	r.says(fork, "f5")
	r.wantOwnHistory(fork, "a", "the turn after")
}

type losingRows struct {
	arialog.Log[[]json.RawMessage]
}

func (l losingRows) ScanRange(from, to uint64, yield func(arialog.Entry[[]json.RawMessage]) bool) {
	arialog.Scan(l.Log, from, to, func(e arialog.Entry[[]json.RawMessage]) bool {
		return e.LT == 2 || yield(e)
	})
}

// The first attempt's body still stands in the pipe, in the middle of its
// scan, when a row is lost; the next attempt has to clear. It must not wait
// for its own reader.
func TestAStuckBodyDoesNotHoldUpTheClearOfTheNextAttempt(t *testing.T) {
	r := newRowsRig(t)
	_, fork := r.translatedPair()
	r.says(fork, "f2", "f3")
	r.restarted()
	var got []string
	attempts := 0
	var ended atomic.Bool
	start := time.Now()
	var guard *time.Timer
	defer func() {
		if guard != nil {
			guard.Stop()
		}
	}()
	err := provider.SendWhole(context.Background(), fork, r.memory(fork), deafBus{}, func(ctx context.Context, _ provider.Bus) error {
		attempts++
		seq, err := provider.RequestRows(r.config(ctx, fork, "a", nil))
		if err != nil {
			return err
		}
		if attempts > 1 {
			if !ended.Load() {
				t.Error("the second attempt began while the first body was still running")
			}
			raws, _ := provider.CollectRows(seq)
			for _, raw := range raws {
				got = append(got, string(raw))
			}
			return nil
		}
		body, err := provider.NewRequestBody(func(w io.Writer) error {
			defer func() { time.Sleep(50 * time.Millisecond); ended.Store(true) }()
			return provider.WriteJSONWithRowSeq(w, struct {
				Rows []json.RawMessage `json:"rows"`
			}{}, "rows", seq)
		}, true)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
		if err != nil {
			return err
		}
		body.Attach(req)
		guard = time.AfterFunc(10*time.Second, func() {
			t.Error("the turn hangs on its own first body")
			_ = req.Body.Close()
		})
		var read []byte
		for !strings.Contains(string(read), `"f1"`) {
			one := make([]byte, 1)
			if _, err := io.ReadFull(req.Body, one); err != nil {
				return err
			}
			read = append(read, one...)
		}
		tail := r.records(fork)[len(r.records(fork))-1]
		r.plant(fork, tail)
		cfg := r.config(ctx, fork, "a", nil)
		lossy, err := provider.RequestRows(provider.CatchUpConfig{
			Context: ctx, Log: cfg.Log, Translator: losingRows{surplusUnseen{cfg.Translator}}, Provider: cfg.Provider,
			Fingerprint: "a", Encode: cfg.Encode,
		})
		if err != nil {
			return err
		}
		provider.CollectRows(lossy)
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := len(r.history(fork)); len(got) != want || attempts != 2 {
		t.Errorf("attempt %d sent %d rows, want %d on the second", attempts, len(got), want)
	}
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Errorf("the turn took %s: it waited for its own first body", took.Round(time.Millisecond))
	}
}

type surplusUnseen struct {
	arialog.Log[[]json.RawMessage]
}

func (l surplusUnseen) Len() int { return l.Log.Len() - 1 }

func (r *rowsRig) isRefusedOnAPinnedRoute(aria string) {
	r.t.Helper()
	bound := errors.New("bound to a different conversation")
	err := provider.SendWhole(provider.WithSingleAttempt(context.Background()), aria, r.memory(aria), deafBus{}, func(ctx context.Context, _ provider.Bus) error {
		seq, err := provider.RequestRows(r.config(ctx, aria, "a", nil))
		if err != nil {
			return err
		}
		body, err := provider.NewRequestBody(func(io.Writer) error { provider.CollectRows(seq); return nil }, true)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/", nil)
		if err != nil {
			return err
		}
		body.Attach(req)
		if _, err := io.ReadAll(req.Body); err != nil {
			return err
		}
		return &provider.ThinkingRefused{Err: bound}
	})
	if !errors.Is(err, bound) {
		r.t.Fatalf("the refused turn ends with %v", err)
	}
}

// A figaro that is refused on a pinned route has no rows left, also after a
// restart. Its parent keeps its own; its forks lose what they inherited and
// send their history all the same.
func TestARefusalOnAPinnedRouteClearsTheViewOfThatFigaro(t *testing.T) {
	for _, refused := range []string{"parent", "fork"} {
		t.Run("the "+refused+" is refused", func(t *testing.T) {
			r := newRowsRig(t)
			parent, fork := r.translatedPair()
			r.wantOwnHistory(parent, "a", "the parent goes on")
			one, other, othersWork := parent, fork, len(r.history(fork))
			if refused == "fork" {
				one, other, othersWork = fork, parent, 0
			}
			r.isRefusedOnAPinnedRoute(one)
			r.restarted()
			if left := len(r.rows(one).Read()); left != 0 {
				t.Errorf("the refused figaro has %d rows left", left)
			}
			r.wantOwnHistory(other, "a", "the other one")
			if r.encoded != othersWork {
				t.Errorf("the other one encoded %d records, want %d", r.encoded, othersWork)
			}
			r.wantOwnHistory(one, "a", "the refused one, next turn")
			if want := len(r.history(one)); r.encoded != want {
				t.Errorf("the refused one encoded %d records, want all %d", r.encoded, want)
			}
		})
	}
}
