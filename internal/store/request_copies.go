package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/arialog"
)

type RowRebuilder interface {
	Fingerprint() string
	Rebuild(ariaID string, source arialog.Log[message.Message], below arialog.Log[[]json.RawMessage]) func(arialog.Entry[message.Message]) (row []json.RawMessage, owed, recordAlone bool, err error)
}

type CopiesDropped struct {
	Seen     int
	Channels int
	Freed    int64
	Aside    int64
}

const copiesPage = 64

func (b *XwalBackend) DropIdleCopies(ctx context.Context, idle, pace time.Duration) (CopiesDropped, error) {
	var out CopiesDropped
	var channels []string
	for _, ch := range b.ownChannels() {
		if strings.HasPrefix(ch, translationPrefix) {
			channels = append(channels, ch)
		}
	}
	files, err := b.store.trunks.RowFilesOf(channels)
	if err != nil {
		return out, err
	}
	cutoff := time.Now().Add(-idle)
	var errs error
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return out, errors.Join(errs, err)
		}
		out.Seen++
		start := time.Now()
		unused := idle > 0 && f.WrittenAt.Before(cutoff)
		if unused && f.Bytes > 0 {
			kept, err := b.dropCopies(f.Trunk, strings.TrimPrefix(f.Channel, translationPrefix))
			switch {
			case errors.Is(err, errNothingToDrop), errors.Is(err, xwal.ErrChannelMoved):
				continue
			case err != nil:
				errs = errors.Join(errs, fmt.Errorf("%s %s: %w", f.Trunk, f.Channel, err))
				continue
			}
			out.Channels++
			out.Freed += f.Bytes + f.Aside - b.store.trunks.TrunkBytes(f.Trunk, []string{f.Channel})
			out.Aside += kept
		} else if !unused && f.Aside > 0 && !f.Forked {
			if err := b.releaseAside(f.Trunk, f.Channel); err != nil && !errors.Is(err, xwal.ErrChannelMoved) {
				errs = errors.Join(errs, fmt.Errorf("%s %s: %w", f.Trunk, f.Channel, err))
			}
		} else {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(max(pace, time.Since(start))):
		}
	}
	return out, errs
}

var errNothingToDrop = errors.New("no rows of its own that can be made again")

func (b *XwalBackend) dropCopies(id, provider string) (int64, error) {
	ch := transChannel(provider)
	from, last, err := b.store.trunks.UnsharedRows(id, ch)
	if err != nil {
		return 0, err
	}
	if last < from {
		return 0, errNothingToDrop
	}
	raw := newXwalLog[[]json.RawMessage](b.store, id, ch, false)
	tail, ok := raw.PeekTail()
	if !ok {
		return 0, errNothingToDrop
	}
	enc, alive, ok := b.rebuilderFor(provider, tail.Fingerprint)
	if !ok {
		return 0, errNothingToDrop
	}
	var body []byte
	if alive {
		kept, err := b.rowsNotMadeAgain(id, raw, enc, from, last)
		if err != nil {
			return 0, err
		}
		kept.Fingerprint = tail.Fingerprint
		if body, err = kept.encode(); err != nil {
			return 0, err
		}
	}
	rows, err := b.OpenTranslator(id, provider)
	if err != nil {
		return 0, err
	}
	cutter, ok := rows.(interface {
		CutToAside(from, last uint64, aside []byte) error
	})
	if !ok {
		return 0, errNothingToDrop
	}
	if err := cutter.CutToAside(from, last, body); err != nil {
		return 0, err
	}
	return int64(len(body)), nil
}

func (b *XwalBackend) rowsNotMadeAgain(id string, rows *xwalLog[[]json.RawMessage], enc RowRebuilder, from, last uint64) (kept asideFile[[]json.RawMessage], err error) {
	below := &rowsBelow{Log: rows, end: from}
	if tail, ok := below.PeekTail(); ok {
		kept.After = tail.FigaroLT
	}
	ir := newXwalLog[message.Message](b.store, id, chanIR, true)
	remake := enc.Rebuild(id, ir, below)
	old, err := b.ownAside(id, rows.channel)
	if err != nil {
		return kept, err
	}
	older := make(map[uint64]asideRow[[]json.RawMessage], len(old.Rows))
	if tail, ok := rows.PeekTail(); ok && tail.Fingerprint == old.Fingerprint {
		for _, r := range old.Rows {
			older[r.FigaroLT] = r
		}
	}
	var page []arialog.Entry[[]json.RawMessage]
	next := from
	for at := kept.After + 1; ; {
		records := ir.ReadFrom(at, copiesPage)
		if len(records) == 0 {
			return kept, nil
		}
		for _, e := range records {
			at = e.LT + 1
			row, owed, recordAlone, err := remake(e)
			if err != nil {
				return kept, fmt.Errorf("make the row of %d again: %w", e.LT, err)
			}
			for {
				if len(page) == 0 && next <= last {
					page = rows.ReadFrom(next, copiesPage)
					next += copiesPage
					if len(page) == 0 {
						return kept, fmt.Errorf("rows from %d do not read", next-copiesPage)
					}
				}
				if len(page) == 0 || page[0].FigaroLT >= e.LT {
					break
				}
				page = page[1:]
			}
			if !owed {
				continue
			}
			hash, err := arialog.FigaroHash(e.Payload)
			if err != nil {
				return kept, err
			}
			held, ok := older[e.LT]
			if len(page) > 0 && page[0].FigaroLT == e.LT {
				held, ok = asideRow[[]json.RawMessage]{FigaroLT: e.LT, FigaroHash: page[0].FigaroHash, Row: page[0].Payload}, true
				if held.FigaroHash == "" {
					held.FigaroHash = hash
				}
			}
			if ok && held.FigaroHash == hash && !(recordAlone && sameRow(held.Row, row)) {
				kept.Rows = append(kept.Rows, held)
			}
		}
	}
}

func (b *XwalBackend) ownAside(id, channel string) (asideFile[[]json.RawMessage], error) {
	asides, err := b.store.trunks.Asides(id, channel)
	if err != nil || len(asides) == 0 || asides[0].Trunk != id {
		return asideFile[[]json.RawMessage]{}, err
	}
	return decodeAside[[]json.RawMessage](asides[0].Body)
}

func (b *XwalBackend) releaseAside(id, channel string) error {
	aside, err := b.ownAside(id, channel)
	if err != nil {
		return err
	}
	rows := newXwalLog[[]json.RawMessage](b.store, id, channel, false)
	tail, ok := rows.PeekTail()
	if !ok {
		return nil
	}
	owed := map[uint64][]json.RawMessage{}
	if aside.Fingerprint == tail.Fingerprint {
		for _, r := range aside.Rows {
			owed[r.FigaroLT] = r.Row
		}
	}
	if len(owed) == 0 && tail.FigaroLT <= aside.After {
		return nil
	}
	rows.ScanRange(0, 0, func(r arialog.Entry[[]json.RawMessage]) bool {
		if want, ok := owed[r.FigaroLT]; ok && sameRow(want, r.Payload) {
			delete(owed, r.FigaroLT)
		}
		return len(owed) > 0
	})
	if len(owed) > 0 {
		return nil
	}
	return b.store.trunks.DropAside(id, channel)
}

func (b *XwalBackend) rebuilderFor(provider, fingerprint string) (enc RowRebuilder, alive, ok bool) {
	if own, registered := b.encoders.get(provider); registered {
		enc, ok = own.(RowRebuilder)
		return enc, ok && sameEncoding(fingerprint, enc.Fingerprint()), ok
	}
	by := b.encoders.by.Load()
	if by == nil {
		return nil, false, false
	}
	family, version := encodingOf(fingerprint)
	for _, other := range *by {
		r, isRebuilder := other.(RowRebuilder)
		if !isRebuilder {
			continue
		}
		if r.Fingerprint() == fingerprint {
			return r, true, true
		}
		if f, v := encodingOf(r.Fingerprint()); f == family && v != version {
			enc, ok = r, true
		}
	}
	return enc, false, ok
}

func sameEncoding(a, b string) bool {
	af, av := encodingOf(a)
	bf, bv := encodingOf(b)
	return af == bf && av == bv
}

func encodingOf(fingerprint string) (family, version string) {
	parts := strings.Split(fingerprint, "/")
	for _, p := range parts[1:] {
		if len(p) > 1 && p[0] == 'v' && strings.Trim(p[1:], "0123456789") == "" {
			return parts[0], p
		}
	}
	return fingerprint, ""
}

func sameRow(a, b []json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) && !sameValue(a[i], b[i]) {
			return false
		}
	}
	return true
}

func sameValue(a, b json.RawMessage) bool {
	x, okX := jsonValue(a)
	y, okY := jsonValue(b)
	return okX && okY && reflect.DeepEqual(x, y)
}

func jsonValue(raw json.RawMessage) (v any, ok bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return v, d.Decode(&v) == nil
}

type asideFile[T any] struct {
	asideHead
	Rows []asideRow[T]
}

type asideHead struct {
	After       uint64 `json:"after"`
	Fingerprint string `json:"fp"`
}

type asideRow[T any] struct {
	FigaroLT   uint64 `json:"lt"`
	FigaroHash string `json:"rec"`
	Row        T      `json:"row"`
}

func (f asideFile[T]) encode() ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	if err := enc.Encode(f.asideHead); err != nil {
		return nil, err
	}
	for _, r := range f.Rows {
		if err := enc.Encode(r); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func decodeAside[T any](body []byte) (f asideFile[T], err error) {
	d := json.NewDecoder(bytes.NewReader(body))
	if err := d.Decode(&f.asideHead); err != nil {
		return f, err
	}
	for d.More() {
		var r asideRow[T]
		if err := d.Decode(&r); err != nil {
			return f, err
		}
		f.Rows = append(f.Rows, r)
	}
	return f, nil
}

func (l *xwalLog[T]) Aside() ([]arialog.Entry[T], error) {
	asides, err := l.store.trunks.Asides(l.ariaID, l.channel)
	if err != nil {
		return nil, err
	}
	var out []arialog.Entry[T]
	through := uint64(math.MaxUint64)
	for _, a := range asides {
		f, err := decodeAside[T](a.Body)
		if err != nil {
			slog.Error("a set of kept rows does not read", "aria", a.Trunk, "channel", l.channel, "err", err)
			continue
		}
		for _, r := range f.Rows {
			if r.FigaroLT <= through {
				out = append(out, arialog.Entry[T]{FigaroLT: r.FigaroLT, FigaroHash: r.FigaroHash, Fingerprint: f.Fingerprint, Payload: r.Row})
			}
		}
		through = min(through, f.After)
	}
	return out, nil
}

func (l *treeLog[T]) Aside() ([]arialog.Entry[T], error) { return arialog.AsideOf(l.inner) }

func (l *treeLog[T]) CutToAside(from, last uint64, aside []byte) error {
	inner, ok := l.inner.(interface {
		CutToAside(from, last uint64, aside []byte) error
	})
	if !ok {
		return errNothingToDrop
	}
	defer l.cache.DropNode(l.node)
	return inner.CutToAside(from, last, aside)
}

func (l *xwalLog[T]) CutToAside(from, last uint64, aside []byte) error {
	return l.store.trunks.CutToAside(l.ariaID, l.channel, from, last, aside)
}

type rowsBelow struct {
	arialog.Log[[]json.RawMessage]
	end uint64
}

func (r *rowsBelow) PeekTail() (arialog.Entry[[]json.RawMessage], bool) {
	page, _ := r.Log.ReadPage(0, r.end, 1)
	if len(page) == 0 {
		return arialog.Entry[[]json.RawMessage]{}, false
	}
	return page[0], true
}
