package xwal

import (
	"encoding/json"
	"errors"
	"fmt"
)

func (x *XWAL) Read(channelName string, channelLT uint64) (uint64, []byte, error) {
	r, err := x.ReadAt(channelName, channelLT)
	if err != nil {
		return 0, nil, err
	}
	return r.MainLT, r.Payload, nil
}

func (x *XWAL) ReadAt(channelName string, channelLT uint64) (Record, error) {
	ch := x.channel(channelName)
	if ch == nil {
		return Record{}, fmt.Errorf("xwal: no channel %q", channelName)
	}
	l, err := ch.Log()
	if err != nil {
		return Record{}, err
	}
	f, err := l.Read(channelLT)
	if err != nil {
		return Record{}, err
	}
	return decodeRecordFrom(channelLT, f, ch.verified)
}

type RecordRun struct {
	Record
	First uint64
}

func (r RecordRun) Versions() uint64 { return r.ChannelLT - r.First + 1 }

func (x *XWAL) RunAt(channelName string, channelLT uint64) (RecordRun, error) {
	ch := x.channel(channelName)
	if ch == nil {
		return RecordRun{}, fmt.Errorf("xwal: no channel %q", channelName)
	}
	l, err := ch.Log()
	if err != nil {
		return RecordRun{}, err
	}
	first, last, frame, err := l.RunAt(channelLT)
	if err != nil {
		return RecordRun{}, err
	}
	rec, err := decodeRecordFrom(last, frame, ch.verified)
	return RecordRun{Record: rec, First: first}, err
}

func (x *XWAL) RangeRuns(channelName string, from, upTo uint64, fn func(RecordRun) error) error {
	for lt := from; lt >= 1 && lt <= upTo; {
		r, err := x.RunAt(channelName, lt)
		if err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
		lt = r.ChannelLT + 1
	}
	return nil
}

func (x *XWAL) Lookup(channelName string, mainLT uint64) (Record, bool, error) {
	ch := x.channel(channelName)
	if ch == nil {
		return Record{}, false, fmt.Errorf("xwal: no channel %q", channelName)
	}
	if channelName == x.main {
		l, err := ch.Log()
		if err != nil {
			return Record{}, false, err
		}
		first, last := l.FirstIndex(), l.LastIndex()
		if first == 0 || mainLT < first || mainLT > last {
			return Record{}, false, nil
		}
		r, err := x.ReadAt(channelName, mainLT)
		if err != nil {
			return Record{}, false, err
		}
		return r, true, nil
	}
	lt, ok, err := ch.lookup(mainLT)
	if err != nil {
		return Record{}, false, err
	}
	if !ok {
		return Record{}, false, nil
	}
	r, err := x.ReadAt(channelName, lt)
	if err != nil {
		return Record{}, false, err
	}
	return r, true, nil
}

func (x *XWAL) RecordsFrom(channelName string, fromMainLT uint64, limit int) ([]Record, error) {
	if limit < 0 {
		return nil, fmt.Errorf("xwal: negative record limit %d", limit)
	}
	ch := x.channel(channelName)
	if ch == nil {
		return nil, fmt.Errorf("xwal: no channel %q", channelName)
	}
	l, oerr := ch.Log()
	if oerr != nil {
		return nil, oerr
	}
	snapshot := l.Snapshot()

	var first uint64
	err := snapshot.ScanFromEnd(0, func(idx uint64, frame []byte) error {
		mainLT, err := decodeMainLT(frame, ch.verified)
		if err != nil {
			return err
		}
		if mainLT < fromMainLT {
			return errStopRange
		}
		first = idx
		return nil
	})
	if err != nil && !errors.Is(err, errStopRange) {
		return nil, err
	}
	if first == 0 {
		return nil, nil
	}

	records := make([]Record, 0)
	err = snapshot.Range(first, func(idx uint64, frame []byte) error {
		record, err := decodeRecordFrom(idx, frame, ch.verified)
		if err != nil {
			return err
		}
		if record.MainLT < fromMainLT {
			return nil
		}
		records = append(records, record)
		if limit > 0 && len(records) == limit {
			return errStopRange
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopRange) {
		return nil, err
	}
	return records, nil
}

func (x *XWAL) LatestChannelRecord(channelName string, minMainLT uint64) (Record, bool, error) {
	ch := x.channel(channelName)
	if ch == nil {
		return Record{}, false, fmt.Errorf("xwal: no channel %q", channelName)
	}
	l, oerr := ch.Log()
	if oerr != nil {
		return Record{}, false, oerr
	}
	var latest Record
	found := false
	err := l.Snapshot().ScanFromEnd(0, func(idx uint64, frame []byte) error {
		record, err := decodeRecordFrom(idx, frame, ch.verified)
		if err != nil {
			return err
		}
		if record.MainLT >= minMainLT {
			latest = record
			found = true
		}
		return errStopRange
	})
	if err != nil && !errors.Is(err, errStopRange) {
		return Record{}, false, err
	}
	return latest, found, nil
}

func (x *XWAL) StateAt(channelName string, channelLT uint64) ([]byte, error) {
	ch := x.channel(channelName)
	if ch == nil {
		return nil, fmt.Errorf("xwal: no channel %q", channelName)
	}
	if ch.kind != ChannelReducible {
		return nil, fmt.Errorf("xwal: channel %q is not reducible", channelName)
	}
	l, err := ch.Log()
	if err != nil {
		return nil, err
	}
	if l.Absent() {
		return append([]byte(nil), ch.initial...), nil
	}
	return l.StateAt(channelLT)
}

func (x *XWAL) SegmentHeaderAt(channelName string, channelLT uint64) ([]byte, uint64, error) {
	ch := x.channel(channelName)
	if ch == nil {
		return nil, 0, fmt.Errorf("xwal: no channel %q", channelName)
	}
	if ch.kind != ChannelReducible {
		return nil, 0, fmt.Errorf("xwal: channel %q is not reducible", channelName)
	}
	l, err := ch.Log()
	if err != nil {
		return nil, 0, err
	}
	if l.Absent() {
		return append([]byte(nil), ch.initial...), 1, nil
	}
	return l.SegmentHeaderAt(channelLT)
}

func (x *XWAL) tailMain(ch *channel) (uint64, bool, error) {
	l, err := ch.Log()
	if err != nil {
		return 0, false, err
	}
	last := l.LastIndex()
	first := l.FirstIndex()
	if first == 0 || last < first {
		return 0, false, nil
	}
	f, err := l.Read(last)
	if err != nil {
		return 0, false, err
	}
	m, err := decodeMainLT(f, ch.verified)
	return m, true, err
}

func (x *XWAL) CursorAt(at uint64, channel string) (uint64, error) {
	if at == 0 {
		return 0, nil
	}
	mainLog, err := x.channel(x.main).Log()
	if err != nil {
		return 0, err
	}
	frame, err := mainLog.Read(at)
	if err != nil {
		return 0, fmt.Errorf("xwal: cursor for %q at main %d: %w", channel, at, err)
	}
	var o frameObj
	if err := json.Unmarshal(frame, &o); err != nil {
		return 0, fmt.Errorf("xwal: decode main %d: %w", at, err)
	}
	if v, ok := o.C[channel]; ok {
		return v, nil
	}
	if !x.unstampedRecords {
		return 0, nil
	}
	lt, ok, lerr := x.channel(channel).lookupAtOrBelow(at)
	if lerr != nil {
		return 0, lerr
	}
	if !ok {
		return 0, nil
	}
	return lt, nil
}
