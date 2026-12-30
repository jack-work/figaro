package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/segment"
)

func (b *XwalBackend) keepScopesBehindTheCut(id string, rel QuarantineRelease) error {
	cut, err := b.FormState(id)
	if err != nil {
		return err
	}
	last := cut
	from := rel.Offset
	for _, seg := range append([]string{rel.Segment}, rel.LaterSegments...) {
		raw, err := os.ReadFile(filepath.Join(rel.Aside, filepath.Base(seg)))
		if err != nil {
			return err
		}
		for line := range bytes.Lines(raw[min(from, int64(len(raw))):]) {
			var frame struct {
				P formRecord `json:"p"`
			}
			whole, _, err := segment.JSONLCodec{}.ReadFrame(bytes.NewReader(line), 0, int64(len(line)))
			if err == nil && json.Unmarshal(whole, &frame) == nil {
				last = last.Apply(frame.P.Patch)
			}
		}
		from = 0
	}
	is, had := cut.Get(form.ScopesKey)
	was, has := last.Get(form.ScopesKey)
	if !has || had && form.NewValue(is).Equal(form.NewValue(was)) {
		return nil
	}
	_, err = b.ApplyFormPrivileged(id, form.Build(cut, map[string]json.RawMessage{form.ScopesKey: was}, nil))
	if err != nil {
		return fmt.Errorf("%s was cut, but its later %s %s could not be written again: %w", id, form.ScopesKey, was, err)
	}
	return nil
}
