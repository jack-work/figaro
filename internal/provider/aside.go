package provider

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type asideKey struct {
	figaroLT uint64
	hash     string
}

func asideRows(cfg CatchUpConfig) map[asideKey][]json.RawMessage {
	if a := attemptOf(cfg.Context); a != nil && a.rebuild == rowsRefused {
		return nil
	}
	rows, err := arialog.AsideOf(cfg.Translator)
	if err != nil {
		slog.Error("the rows set aside for an idle figaro do not read; its earlier thinking is left out",
			"provider", cfg.Provider, "channel", cfg.channel(), "err", err)
		return nil
	}
	var out map[asideKey][]json.RawMessage
	for _, r := range rows {
		if r.Fingerprint != cfg.Fingerprint {
			continue
		}
		if out == nil {
			out = make(map[asideKey][]json.RawMessage, len(rows))
		}
		at := asideKey{r.FigaroLT, r.FigaroHash}
		if _, nearer := out[at]; !nearer {
			out[at] = r.Payload
		}
	}
	return out
}

func (o *OnAppend) Fingerprint() string { return o.fingerprint() }

func (o *OnAppend) Rebuild(ariaID string, source arialog.Log[message.Message], below arialog.Log[[]json.RawMessage]) func(arialog.Entry[message.Message]) (row []json.RawMessage, owed, recordAlone bool, err error) {
	d := NewDeriver(o.bound(ariaID), o.studies(ariaID))
	d.SeedAt(source, below)
	return func(e arialog.Entry[message.Message]) ([]json.RawMessage, bool, bool, error) {
		row, owed, err := d.Row(e, o.encode)
		if err != nil || !owed {
			return row, owed, false, err
		}
		bare, _ := SendableImages(e.Payload)
		bare.LogicalTime, bare.Patches = e.LT, nil
		alone, err := o.encode(bare, form.Snapshot{})
		same := slices.EqualFunc(row, alone, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
		return row, true, same && err == nil, nil
	}
}
