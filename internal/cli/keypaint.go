package cli

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/jack-work/figaro/internal/mark"
	figOtel "github.com/jack-work/figaro/internal/otel"
)

type paintView uint8

const (
	viewTranscript paintView = iota
	viewPit
	viewSearch
	viewCommand
	viewComposer
	paintViews
)

var paintViewNames = [paintViews]string{
	viewTranscript: "transcript",
	viewPit:        "pit",
	viewSearch:     "search",
	viewCommand:    "command",
	viewComposer:   "composer",
}

var paintViewAttrs = func() (out [paintViews]otelmetric.MeasurementOption) {
	for v, name := range paintViewNames {
		out[v] = otelmetric.WithAttributeSet(attribute.NewSet(attribute.String("view", name)))
	}
	return out
}()

func (v paintView) String() string { return paintViewNames[v] }

const keysAwaitingMax = 256

const slowKey = 100 * time.Millisecond

type awaitingKey struct {
	read, handled time.Time
	filled        time.Duration
}

type keysAwaitingPaint struct {
	at        []awaitingKey
	render    time.Duration
	frames    int
	refused   int
	frameAt   time.Time
	fillSpent time.Duration
	fillMark  time.Duration
}

type keyWait struct {
	view    paintView
	total   time.Duration
	input   time.Duration
	fill    time.Duration
	render  time.Duration
	frames  int
	refused int
	slow    int
	live    bool
	pending int
}

func (k *keysAwaitingPaint) arrived(read, handled time.Time) {
	if len(k.at) < keysAwaitingMax {
		k.at = append(k.at, awaitingKey{read: read, handled: handled, filled: k.fillMark})
	}
}

func (k *keysAwaitingPaint) owed() bool { return len(k.at) > 0 }

func (k *keysAwaitingPaint) frameBegins(at time.Time) { k.frameAt = at }

func (k *keysAwaitingPaint) frameEnds(at time.Time) {
	if k.owed() && !k.frameAt.IsZero() {
		k.render += at.Sub(k.frameAt)
		k.frames++
	}
	k.frameAt = time.Time{}
}

func (k *keysAwaitingPaint) frameRefused() {
	if k.owed() {
		k.refused++
	}
}

func (k *keysAwaitingPaint) filled(d time.Duration) { k.fillSpent += d }

func (k *keysAwaitingPaint) painted(view paintView, at time.Time, state func() (live bool, pending int)) *keyWait {
	if len(k.at) == 0 {
		return nil
	}
	ctx := context.Background()
	var slowest *awaitingKey
	slow := 0
	for i := range k.at {
		key := &k.at[i]
		d := at.Sub(key.read)
		figOtel.RecordKeyToPaint(ctx, d, paintViewAttrs[view])
		if mark.Enabled() {
			mark.Mark("key.paint", "view", view.String(), "ms", float64(d.Microseconds())/1000)
		}
		if d > slowKey {
			slow++
			if slowest == nil || key.read.Before(slowest.read) {
				slowest = key
			}
		}
	}
	figOtel.AddFramesSkipped(ctx, len(k.at)-1, paintViewAttrs[view])
	var w *keyWait
	if slowest != nil {
		render := k.render
		frames := k.frames
		if !k.frameAt.IsZero() {
			render += at.Sub(k.frameAt)
			frames++
		}
		live, pending := state()
		w = &keyWait{
			view:    view,
			total:   at.Sub(slowest.read),
			input:   slowest.handled.Sub(slowest.read),
			fill:    k.fillSpent - slowest.filled,
			render:  render,
			frames:  frames,
			refused: k.refused,
			slow:    slow,
			live:    live,
			pending: pending,
		}
		w.report()
	}
	k.reset()
	return w
}

func (k *keysAwaitingPaint) reset() {
	k.at = k.at[:0]
	k.render, k.frames, k.refused = 0, 0, 0
}

func (k *keysAwaitingPaint) forget() { k.reset() }

func msOf(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (w *keyWait) report() {
	attrs := []any{
		"view", w.view.String(), "ms", msOf(w.total), "slow_keys", w.slow,
		"input_ms", msOf(w.input), "fill_ms", msOf(w.fill), "render_ms", msOf(w.render),
		"frames", w.frames, "refused", w.refused, "live", w.live, "rows_pending", w.pending,
	}
	if mark.Enabled() {
		mark.Mark("key.slow", attrs...)
	}
	slog.Warn("a key waited over 100 ms for its frame", attrs...)
}

func (t *transcript) paintView() paintView {
	switch t.openPit() {
	case pitNothing:
		return viewTranscript
	case pitComposer:
		return viewComposer
	case pitSearch:
		return viewSearch
	case pitCommand:
		return viewCommand
	}
	return viewPit
}

func (t *transcript) answerKeys() {
	if t.switching != 0 || t.awaiting && t.pit.shown == t.awaitShown {
		return
	}
	t.keys.painted(t.paintView(), time.Now(), t.paintState)
}

func (t *transcript) paintState() (live bool, pending int) {
	return t.client != nil && t.openMessage() != nil, t.rowsPending()
}

func (t *transcript) owesKeys() bool {
	return t.dirty || t.switching != 0 || t.awaiting && t.pit.shown == t.awaitShown
}

func switchesSubject(line string) bool {
	argv := tokenize(line)
	if len(argv) == 0 {
		return false
	}
	return pagerVerb(argv[0]).Switches
}
