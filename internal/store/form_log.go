package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/message"
)

const FormLogCap = 1000

type FormLogQuery struct {
	Keys  []string
	After uint64
	Until uint64
	Since time.Time
	Limit int
	Tail  bool
}

type FormLogRecord struct {
	Version uint64
	At      time.Time
	Origin  Origin
	Roles   []RoleRef
	Patch   message.Patch
}

type FormLogPage struct {
	Head    uint64
	Floor   uint64
	Records []FormLogRecord
	More    bool
}

type RoleRef struct {
	ID   string
	Name string
}

var ErrNoFormLog = errors.New("form log: this form keeps no readable history")

type formRecordLog interface {
	RecordBounds() (first, last uint64, err error)
	RangeRecords(from, upTo uint64, fn func(index uint64, at int64, payload []byte) error) error
}

func (f *Form) Log(q FormLogQuery) (FormLogPage, error) {
	rl, ok := f.log.(formRecordLog)
	if !ok {
		return FormLogPage{}, ErrNoFormLog
	}
	first, last, err := rl.RecordBounds()
	if err != nil {
		return FormLogPage{}, err
	}
	page := FormLogPage{Head: last, Floor: first}
	limit := q.Limit
	if limit <= 0 || limit > FormLogCap {
		limit = FormLogCap
	}
	from := max(first, q.After+1)
	upTo := last
	if q.Until > 0 && q.Until < upTo {
		upTo = q.Until
	}
	if last == 0 || from > upTo {
		return page, nil
	}
	errEnough := errors.New("enough")
	err = rl.RangeRecords(from, upTo, func(index uint64, at int64, payload []byte) error {
		if !q.Since.IsZero() && (at == 0 || time.UnixMilli(at).Before(q.Since)) {
			return nil
		}
		var r formRecord
		if err := json.Unmarshal(payload, &r); err != nil {
			return fmt.Errorf("form log: record %d: %w", index, err)
		}
		patch, ok := r.Patch.Within(q.Keys)
		if !ok {
			return nil
		}
		if !q.Tail && len(page.Records) == limit {
			page.More = true
			return errEnough
		}
		rec := FormLogRecord{Version: index, Origin: r.origin(), Patch: patch}
		if at != 0 {
			rec.At = time.UnixMilli(at).UTC()
		}
		page.Records = append(page.Records, rec)
		if q.Tail && len(page.Records) > 2*limit {
			page.Records = slices.Delete(page.Records, 0, len(page.Records)-limit)
			page.More = true
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return FormLogPage{}, err
	}
	if q.Tail && len(page.Records) > limit {
		page.Records = page.Records[len(page.Records)-limit:]
		page.More = true
	}
	return page, nil
}

func (l *xwalFormLog) RecordBounds() (uint64, uint64, error) {
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return 0, 0, err
	}
	defer xw.Close()
	if err := xw.OpenChannel(chanForm); err != nil {
		return 0, 0, err
	}
	first, last, _ := xw.ChannelBounds(chanForm)
	first = max(first, xw.ChannelFloor(chanForm)+1, 1)
	if last == 0 {
		first = 0
	}
	return first, last, nil
}

func (l *xwalFormLog) RangeRecords(from, upTo uint64, fn func(uint64, int64, []byte) error) error {
	xw, err := l.backend.store.openNode(l.ariaID)
	if err != nil {
		return err
	}
	defer xw.Close()
	for lt := from; lt >= 1 && lt <= upTo; lt++ {
		rec, err := xw.ReadAt(chanForm, lt)
		if err != nil {
			return err
		}
		if err := fn(lt, rec.TS, rec.Payload); err != nil {
			return err
		}
	}
	return nil
}

func (b *XwalBackend) FormLog(ariaID string, q FormLogQuery) (FormLogPage, error) {
	if _, ok := b.store.Node(ariaID); !ok || isReservedForm(ariaID) {
		return FormLogPage{}, fmt.Errorf("%w: %s is not a stored form", ErrNoFormLog, ariaID)
	}
	f, err := b.visibleForm(ariaID)
	if err != nil {
		return FormLogPage{}, err
	}
	page, err := f.Log(q)
	if err != nil {
		return FormLogPage{}, err
	}
	b.rolesMu.Lock()
	for i, r := range page.Records {
		for _, id := range r.Origin.Roles {
			page.Records[i].Roles = append(page.Records[i].Roles, RoleRef{ID: id, Name: b.roles.names[id]})
		}
	}
	b.rolesMu.Unlock()
	return page, nil
}

func ParseAge(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%q is not a number of days", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q is not a duration", s)
	}
	return d, nil
}
