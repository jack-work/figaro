package store

// xwalLog adapts one channel of an aria's xwal to Log[T]; every read opens the
// node afresh.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sync"
	"time"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/figwal/xwal"
)

type xwalLog[T any] struct {
	store   *XwalStore
	ariaID  string
	channel string
	isMain  bool
	strict  bool
}

var _ arialog.Log[any] = (*xwalLog[any])(nil)

func newXwalLog[T any](store *XwalStore, ariaID, channel string, isMain bool) *xwalLog[T] {
	return &xwalLog[T]{store: store, ariaID: ariaID, channel: channel, isMain: isMain}
}

// entryMeta is the sidecar a row carries beside its payload, through xwal's
// opaque meta slot. A bare JSON string still decodes: rows written before this
// shape carry only the fingerprint.
type entryMeta struct {
	Fingerprint string `json:"fp,omitempty"`
	FigaroHash  string `json:"rec,omitempty"`
}

func encodeMeta(fp, recordHash string) []byte {
	if fp == "" && recordHash == "" {
		return nil
	}
	b, _ := json.Marshal(entryMeta{Fingerprint: fp, FigaroHash: recordHash})
	return b
}

func decodeMeta(meta []byte) (fingerprint, recordHash string) {
	if len(meta) == 0 {
		return "", ""
	}
	var obj entryMeta
	if err := json.Unmarshal(meta, &obj); err == nil {
		return obj.Fingerprint, obj.FigaroHash
	}
	var legacy string
	_ = json.Unmarshal(meta, &legacy)
	return legacy, ""
}

// decodeRecord owns its bytes; everything that can outlive the read goes
// through it (see rowsplit.go).
func decodeRecord[T any](r xwal.Record) (arialog.Entry[T], bool) {
	return decodeRecordInto[T](r, false)
}

// decodeRecordAliased hands back windows onto r.Payload. Only ScanRange may
// call it: the row is written to the wire and dropped.
func decodeRecordAliased[T any](r xwal.Record) (arialog.Entry[T], bool) {
	return decodeRecordInto[T](r, true)
}

func decodeRecordInto[T any](r xwal.Record, alias bool) (arialog.Entry[T], bool) {
	var v T
	if _, stampsOnly := any(&v).(*studyStampsOnly); !stampsOnly && len(r.Payload) > 0 {
		if !(alias && aliasRows(r.Payload, &v)) {
			if err := json.Unmarshal(r.Payload, &v); err != nil {
				return arialog.Entry[T]{}, false
			}
		}
	}
	return arialog.Entry[T]{
		LT:                 r.ChannelLT,
		FigaroLT:           r.MainLT,
		Payload:            v,
		Fingerprint:        fingerprintOf(r.Meta),
		FigaroHash:         recordHashOf(r.Meta),
		FormChannelVersion: r.Cursors[chanForm],
		StudyVersions:      studyCursors(r.Cursors),
		StudyGone:          goneStudies(r.Cursors),
		EncodedBytes:       len(r.Payload),
	}, true
}

func (l *xwalLog[T]) openOnce(fn func(*xwal.XWAL) error) error {
	xw, err := l.store.openNode(l.ariaID)
	if err != nil {
		return err
	}
	defer xw.Close()
	return fn(xw)
}

const unopenedSaidEvery = time.Minute

var unopenedSaid sync.Map

func (l *xwalLog[T]) read(fn func(*xwal.XWAL) error) {
	err := l.openOnce(fn)
	if err == nil || errors.Is(err, ErrClosed) || errors.Is(err, xwal.ErrUnknownTrunk) || errors.Is(err, xwal.ErrBeingDeleted) {
		return
	}
	key, now := l.ariaID+"/"+l.channel, time.Now()
	if last, said := unopenedSaid.Load(key); said && now.Sub(last.(time.Time)) < unopenedSaidEvery {
		return
	}
	unopenedSaid.Store(key, now)
	slog.Warn("a channel cannot be opened, so its reader is told of no records", "aria", l.ariaID, "channel", l.channel, "err", err)
}

func (l *xwalLog[T]) Read() []arialog.Entry[T] {
	var out []arialog.Entry[T]
	l.read(func(xw *xwal.XWAL) error {
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		out = make([]arialog.Entry[T], 0, last-first+1)
		for lt := first; lt <= last; lt++ {
			r, err := xw.ReadAt(l.channel, lt)
			if err != nil {
				continue
			}
			if e, ok := l.decodeRecord(r, false); ok {
				out = append(out, e)
			}
		}
		return nil
	})
	return out
}

func (l *xwalLog[T]) TailAfter(lt uint64) ([]arialog.Entry[T], int) {
	var (
		out   []arialog.Entry[T]
		total int
	)
	l.read(func(xw *xwal.XWAL) error {
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		total = int(last-first) + 1
		start := first
		if lt+1 > start {
			start = lt + 1
		}
		for at := start; at <= last; at++ {
			r, err := xw.ReadAt(l.channel, at)
			if err != nil {
				continue
			}
			if e, ok := l.decodeRecord(r, false); ok {
				out = append(out, e)
			}
		}
		return nil
	})
	return out, total
}

// ScanRange walks (from..to] under one open, handing each record over before
// the next is read.
func (l *xwalLog[T]) ScanRange(from, to uint64, yield func(arialog.Entry[T]) bool) {
	l.read(func(xw *xwal.XWAL) error {
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		start := first
		if from+1 > start {
			start = from + 1
		}
		if to > 0 && to < last {
			last = to
		}
		for lt := start; lt <= last; lt++ {
			r, err := xw.ReadAt(l.channel, lt)
			if err != nil {
				continue
			}
			e, ok := l.decodeRecord(r, true)
			if !ok {
				continue
			}
			if !yield(e) {
				return nil
			}
		}
		return nil
	})
}

// ok is false for an empty channel.
func channelBounds(xw *xwal.XWAL, channel string) (first, last uint64, ok bool, err error) {
	first, last, err = xw.ChannelBounds(channel)
	// first == 0 with last > 0: the channel starts at index 1 with no parent
	// to inherit from.
	if first == 0 {
		if last == 0 {
			return 0, 0, false, err
		}
		first = 1
	}
	if last < first {
		return 0, 0, false, err
	}
	return first, last, true, nil
}

// TailBudgeted reads backward from the tail, decoding only what it keeps,
// until budget or maxRows is reached.
func (l *xwalLog[T]) TailBudgeted(budget, maxRows, num, denom int) ([]arialog.Entry[T], int) {
	var (
		out   []arialog.Entry[T]
		total int
	)
	l.read(func(xw *xwal.XWAL) error {
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		total = int(last-first) + 1

		bytes := 0
		for lt := last; lt >= first; lt-- {
			r, err := xw.ReadAt(l.channel, lt)
			if err != nil {
				if lt == first {
					break
				}
				continue
			}
			// The size gate runs on the ENCODED record, before decode. Always
			// keep at least one entry: PeekTail and the append path read it.
			cost := len(r.Payload) * num / denom
			if len(out) > 0 {
				if budget > 0 && bytes+cost > budget {
					break
				}
				if maxRows > 0 && len(out) >= maxRows {
					break
				}
			}
			e, decoded := l.decodeRecord(r, false)
			if !decoded {
				if lt == first {
					break
				}
				continue
			}
			out = append(out, e)
			bytes += cost
			if lt == first {
				break // uint64 would wrap
			}
		}
		return nil
	})
	// Read backward, returned ascending.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, total
}

func (l *xwalLog[T]) Len() int {
	n := 0
	l.read(func(xw *xwal.XWAL) error {
		first, last, ok, err := channelBounds(xw, l.channel)
		if ok {
			n = int(last-first) + 1
		}
		return err
	})
	return n
}

// ReadFrom takes a coordinate in this channel's own index: on the main channel
// main-LT equals channel-LT, and the translation channels are addressed by
// their own LT, so the start index is the coordinate.
func (l *xwalLog[T]) ReadFrom(lt uint64, n int) []arialog.Entry[T] {
	var out []arialog.Entry[T]
	l.read(func(xw *xwal.XWAL) error {
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		if n > 0 {
			out = make([]arialog.Entry[T], 0, n)
		}
		start := first
		if lt > first {
			start = lt
		}
		for i := start; i <= last && (n <= 0 || len(out) < n); i++ {
			r, err := xw.ReadAt(l.channel, i)
			if err != nil {
				continue
			}
			if e, ok := l.decodeRecord(r, false); ok {
				out = append(out, e)
			}
		}
		return nil
	})
	return out
}

// ReadPage reads and decodes only the records the page returns: the window is
// arithmetic on the bounds. total is the channel's extent, as Len reports it.
func (l *xwalLog[T]) ReadPage(from, before uint64, n int) ([]arialog.Entry[T], int) {
	var out []arialog.Entry[T]
	total := 0
	l.read(func(xw *xwal.XWAL) error {
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		total = int(last-first) + 1
		read := func(lt uint64) (arialog.Entry[T], bool) {
			r, err := xw.ReadAt(l.channel, lt)
			if err != nil {
				return arialog.Entry[T]{}, false
			}
			return l.decodeRecord(r, false)
		}
		if before > 0 {
			if n <= 0 {
				return nil
			}
			// Backward from before-1 until n are found. A record that does not
			// read is skipped, as Read skips it.
			top := last
			if before-1 < top {
				top = before - 1
			}
			for lt := top; lt >= first && len(out) < n; lt-- {
				if e, ok := read(lt); ok {
					out = append(out, e)
				}
				if lt == 0 {
					break
				}
			}
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
			return nil
		}
		start := first
		if from > start {
			start = from
		}
		for lt := start; lt <= last && (n <= 0 || len(out) < n); lt++ {
			if e, ok := read(lt); ok {
				out = append(out, e)
			}
		}
		return nil
	})
	if out == nil && before > 0 && n > 0 {
		out = []arialog.Entry[T]{}
	}
	return out, total
}

// TailSnapshot reads from the tail coordinate rather than materializing the
// channel; without it the generic helper falls back to Read(), quadratic over
// a conversation.
func (l *xwalLog[T]) TailSnapshot(n int) []arialog.Entry[T] {
	var from uint64
	var ok bool
	l.read(func(xw *xwal.XWAL) error {
		var err error
		from, _, ok, err = tailWindow(xw, l.channel, n)
		return err
	})
	if !ok {
		return nil
	}
	return l.ReadFrom(from, n)
}

func tailWindow(xw *xwal.XWAL, channel string, n int) (from, last uint64, ok bool, err error) {
	if n <= 0 {
		return 0, 0, false, nil
	}
	first, last, ok, err := channelBounds(xw, channel)
	if !ok {
		return 0, 0, false, err
	}
	from = last - uint64(n) + 1
	if n >= int(last) || from < first {
		from = first
	}
	return from, last, true, nil
}

func (l *xwalLog[T]) tailEnds(n int) (oldest, newest arialog.Entry[T], ok bool) {
	l.read(func(xw *xwal.XWAL) error {
		from, last, inWindow, err := tailWindow(xw, l.channel, n)
		if !inWindow {
			return err
		}
		a, err := xw.ReadAt(l.channel, from)
		if err != nil {
			return nil
		}
		b, err := xw.ReadAt(l.channel, last)
		if err != nil {
			return nil
		}
		oldest, newest, ok = recordCoords[T](a), recordCoords[T](b), true
		return nil
	})
	return oldest, newest, ok
}

func (l *xwalLog[T]) coordsAt(lt uint64) (at arialog.Entry[T], ok bool) {
	l.read(func(xw *xwal.XWAL) error {
		r, err := xw.ReadAt(l.channel, lt)
		if err != nil {
			return nil
		}
		at, ok = recordCoords[T](r), true
		return nil
	})
	return at, ok
}

func recordCoords[T any](r xwal.Record) arialog.Entry[T] {
	return arialog.Entry[T]{LT: r.ChannelLT, FigaroLT: r.MainLT}
}

func (l *xwalLog[T]) Lookup(figaroLT uint64) (arialog.Entry[T], bool) {
	var (
		rec xwal.Record
		hit bool
	)
	l.read(func(xw *xwal.XWAL) error {
		r, ok, err := xw.Lookup(l.channel, figaroLT)
		if err == nil && ok {
			rec, hit = r, true
			return nil
		}
		// figwal's mid-life-added channels have an empty FK on reopen
		// (buildFK bails when FirstIndex walks to an empty parent).
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		for lo, hi := first, last; lo <= hi; {
			mid := lo + (hi-lo)/2
			at := mid
			rr, rerr := xw.ReadAt(l.channel, at)
			for rerr != nil && at < hi {
				at++
				rr, rerr = xw.ReadAt(l.channel, at)
			}
			switch {
			case rerr != nil || rr.MainLT > figaroLT:
				hi = mid - 1
			case rr.MainLT < figaroLT:
				lo = at + 1
			default:
				rec, hit = rr, true
				hi = mid - 1
			}
		}
		return nil
	})
	if !hit {
		return arialog.Entry[T]{}, false
	}
	return l.decodeRecord(rec, false)
}

// ForkBase is the first coordinate this node owns in the channel's own key
// space, 0 where nothing is inherited. It is not the main channel's fork base.
func (l *xwalLog[T]) ForkBase() (uint64, bool) {
	var (
		base  uint64
		found bool
	)
	l.read(func(xw *xwal.XWAL) error {
		base, found = xw.ChannelForkBase(l.channel)
		return nil
	})
	return base, found
}

func (l *xwalLog[T]) Extent() (e arialog.Extent[T], err error) {
	err = l.openOnce(func(xw *xwal.XWAL) error {
		if err := xw.OpenChannel(l.channel); err != nil {
			return err
		}
		e.Meets = true
		if !l.isMain {
			if e.Meets, err = xw.InheritedMeetsOwn(l.channel); err != nil {
				return err
			}
		}
		first, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		e.Rows = int(last-first) + 1
		r, err := xw.ReadAt(l.channel, last)
		if err != nil {
			var broken *fs.PathError
			if errors.As(err, &broken) {
				return err
			}
			return nil
		}
		e.Tail, e.TailReads = decodeRecord[T](r)
		return nil
	})
	return e, err
}

func (l *xwalLog[T]) PeekTail() (arialog.Entry[T], bool) {
	var (
		rec xwal.Record
		hit bool
	)
	l.read(func(xw *xwal.XWAL) error {
		_, last, ok, err := channelBounds(xw, l.channel)
		if !ok {
			return err
		}
		r, err := xw.ReadAt(l.channel, last)
		if err != nil {
			return nil
		}
		rec, hit = r, true
		return nil
	})
	if !hit {
		return arialog.Entry[T]{}, false
	}
	return l.decodeRecord(rec, false)
}

// Append routes through Trunks, which serializes against topology changes inside figwal.
func (l *xwalLog[T]) Append(e arialog.Entry[T]) (arialog.Entry[T], error) {
	payload, err := json.Marshal(e.Payload)
	if err != nil {
		return arialog.Entry[T]{}, fmt.Errorf("xwalLog append marshal: %w", err)
	}
	meta := encodeMeta(e.Fingerprint, e.FigaroHash)
	if l.isMain {
		// The stamp moment: beside the own-channel cursors, record where every
		// observed form stands.
		_, lt, cursors, aerr := l.store.trunks.AppendCursors(l.ariaID, payload, meta, l.store.observedCursors(l.ariaID))
		if aerr != nil {
			return arialog.Entry[T]{}, aerr
		}
		e.LT = lt
		e.FigaroLT = lt
		if serr := l.store.syncChannel(l.ariaID, l.channel, lt); serr != nil {
			return arialog.Entry[T]{}, fmt.Errorf("sync %s: %w", l.channel, serr)
		}
		// The stamp comes back from the append that wrote it, computed under
		// the main channel's lock.
		e.FormChannelVersion = cursors[chanForm]
		e.StudyVersions = studyCursors(cursors)
		e.StudyGone = goneStudies(cursors)
		return e, nil
	}
	appendTo := l.store.trunks.Append
	if l.strict {
		appendTo = l.store.trunks.AppendNew
	}
	lt, aerr := appendTo(l.ariaID, l.channel, e.FigaroLT, payload, meta)
	if aerr != nil {
		return arialog.Entry[T]{}, aerr
	}
	if serr := l.store.syncChannel(l.ariaID, l.channel, lt); serr != nil {
		return arialog.Entry[T]{}, fmt.Errorf("sync %s: %w", l.channel, serr)
	}
	e.LT = lt
	return e, nil
}

func (l *xwalLog[T]) AppendBatch(rows []arialog.Entry[T]) ([]arialog.Entry[T], error) {
	if l.isMain {
		return nil, fmt.Errorf("xwalLog append batch: %s takes one record at a time", l.channel)
	}
	batch := make([]xwal.ChannelRow, len(rows))
	for i, e := range rows {
		payload, err := json.Marshal(e.Payload)
		if err != nil {
			return nil, fmt.Errorf("xwalLog append marshal: %w", err)
		}
		batch[i] = xwal.ChannelRow{MainLT: e.FigaroLT, Payload: payload, Meta: encodeMeta(e.Fingerprint, e.FigaroHash)}
	}
	appendTo := l.store.trunks.AppendBatch
	if l.strict {
		appendTo = l.store.trunks.AppendBatchNew
	}
	first, err := appendTo(l.ariaID, l.channel, batch)
	if err != nil {
		return nil, err
	}
	out := make([]arialog.Entry[T], len(rows))
	for i, e := range rows {
		e.LT = first + uint64(i)
		out[i] = e
	}
	return out, nil
}

// Clear goes through Store.Clear, which drops the pending flush buffer
// atomically with the on-disk wipe; a raw XWAL.Clear would race the flusher
// into resurrecting wiped records.
func (l *xwalLog[T]) Clear() error {
	return l.store.trunks.Clear(l.ariaID, l.channel)
}

func (l *xwalLog[T]) TruncateFrom(lt uint64) error {
	return l.store.trunks.TruncateFrom(l.ariaID, l.channel, lt)
}

func fingerprintOf(meta []byte) string { fp, _ := decodeMeta(meta); return fp }

func recordHashOf(meta []byte) string { _, h := decodeMeta(meta); return h }

func (l *xwalLog[T]) decodeRecord(r xwal.Record, alias bool) (arialog.Entry[T], bool) {
	e, ok := decodeRecordInto[T](r, alias)
	if ok {
		e.StudyVersions = l.store.studyCursors(r.Cursors)
		e.StudyGone = goneStudies(r.Cursors)
	}
	return e, ok
}
