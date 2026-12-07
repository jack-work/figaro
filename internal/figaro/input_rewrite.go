package figaro

import (
	"context"
	"fmt"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/config"
)

type InputView struct {
	AriaID   string
	Form     form.Snapshot
	Log      LogReader
	Settings *config.Loaded
}

type LogReader interface {
	Lookup(figaroLT uint64) (arialog.Entry[message.Message], bool)
}

type InputRewrite interface {
	Name() string
	Rewrite(ctx context.Context, view InputView, text string) (string, error)
}

var quaRewrites = []InputRewrite{formRefs{}, quoteRewrite{}}

func (a *Agent) rewriteInput(ctx context.Context, text string) (string, error) {
	if text == "" {
		return text, nil
	}
	view := InputView{AriaID: a.id, Log: a.figLog, Settings: a.settings}
	if a.form != nil {
		view.Form = a.form.Snapshot()
	}
	for _, rw := range quaRewrites {
		out, err := rw.Rewrite(ctx, view, text)
		if err != nil {
			return "", fmt.Errorf("%s: %w", rw.Name(), err)
		}
		text = out
	}
	return text, nil
}
