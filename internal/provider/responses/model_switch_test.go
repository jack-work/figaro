package responses

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
)

type opensLate struct {
	*arialog.MemLog[[]json.RawMessage]
	failed bool
}

func (l *opensLate) Extent() (arialog.Extent[[]json.RawMessage], error) {
	if !l.failed {
		l.failed = true
		return arialog.Extent[[]json.RawMessage]{}, errors.New("too many open files")
	}
	return arialog.ExtentOf[[]json.RawMessage](l.MemLog)
}

// A new model over rows that do not open at first: that turn fails and says
// that asking again is safe, and the next one sends the whole history for the
// new model.
func TestAModelSwitchOverRowsThatOpenLateAsksAgainWhole(t *testing.T) {
	log := newResponsesInputLog(t)
	mem := arialog.NewMemLog[[]json.RawMessage]()
	for _, e := range log.Read() {
		if _, err := mem.Append(arialog.Entry[[]json.RawMessage]{
			FigaroLT: e.LT, Payload: []json.RawMessage{json.RawMessage(`"old model"`)}, Fingerprint: testFingerprint("old"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows := &opensLate{MemLog: mem}
	p := New(provider.Knobs{Model: "gpt-5.6-terra", MaxTokens: 64}, &staticResponseTokenSource{token: "test-token"}, testConfig,
		func(string) (arialog.Log[[]json.RawMessage], error) { return rows, nil })
	in := provider.SendInput{AriaID: "aria", FigLog: log, MaxTokens: 64}
	if _, err := p.inputFor(context.Background(), in); !errors.Is(err, provider.ErrRowsUnchecked) || !strings.Contains(err.Error(), "asking again is safe") {
		t.Fatalf("the turn over rows that do not open ends with %v", err)
	}
	input, err := p.inputFor(context.Background(), in)
	if err != nil || len(input) != log.Len() {
		t.Fatalf("the next turn sends %d rows of %d, %v", len(input), log.Len(), err)
	}
	for _, raw := range input {
		if string(raw) == `"old model"` {
			t.Error("a row of the old model went out")
		}
	}
}
