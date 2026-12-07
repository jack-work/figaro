package provider

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type OnAppend struct {
	name        string
	encode      func(message.Message, form.Snapshot) ([]json.RawMessage, error)
	fingerprint func() string
	bound       func(ariaID string) Form
	studies     func(ariaID string) map[string]Form
	translator  func(ariaID string) (arialog.Log[[]json.RawMessage], error)

	mu sync.Mutex
	at map[string]*Deriver
}

func NewOnAppend(
	name string,
	encode func(message.Message, form.Snapshot) ([]json.RawMessage, error),
	fingerprint func() string,
	bound func(ariaID string) Form,
	studies func(ariaID string) map[string]Form,
	translator func(ariaID string) (arialog.Log[[]json.RawMessage], error),
) *OnAppend {
	return &OnAppend{
		name: name, encode: encode, fingerprint: fingerprint,
		bound: bound, studies: studies, translator: translator,
		at: map[string]*Deriver{},
	}
}

func (o *OnAppend) Provider() string { return o.name }

func (o *OnAppend) EncodeEntry(ariaID string, source arialog.Log[message.Message], e arialog.Entry[message.Message]) ([]json.RawMessage, string, error) {
	o.mu.Lock()
	d, ok := o.at[ariaID]
	if !ok {
		d = NewDeriver(o.bound(ariaID), o.studies(ariaID))
		var rows arialog.Log[[]json.RawMessage]
		if o.translator != nil {
			var err error
			if rows, err = o.translator(ariaID); err != nil {
				o.mu.Unlock()
				return nil, "", fmt.Errorf("seed %s cursor: %w", o.name, err)
			}
		}
		d.SeedAt(source, rows)
		o.at[ariaID] = d
	}
	msg, snap, translatable := d.Next(e)
	if !translatable {
		o.mu.Unlock()
		return nil, "", nil
	}
	encoded, err := o.encode(msg, snap)
	if err != nil {
		o.mu.Unlock()
		return nil, "", err
	}
	if len(encoded) == 0 {
		o.mu.Unlock()
		return []json.RawMessage{}, o.fingerprint(), nil
	}
	d.Commit(e, msg)
	o.mu.Unlock()
	return encoded, o.fingerprint(), nil
}

func (o *OnAppend) Forget(ariaID string) {
	o.mu.Lock()
	delete(o.at, ariaID)
	o.mu.Unlock()
}
