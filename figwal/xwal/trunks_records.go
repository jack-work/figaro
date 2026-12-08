package xwal

func (t *Trunks) DiscardFrom(trunk, channel string, channelLT uint64) error {
	x, err := t.Head(trunk)
	if err != nil {
		return err
	}
	defer x.Close()
	return x.DiscardFrom(channel, channelLT)
}

func (t *Trunks) AppendCursors(trunk string, payload, meta []byte, extra map[string]uint64) (string, uint64, map[string]uint64, error) {
	return t.appendMainWith(trunk, payload, meta, extra)
}

func (t *Trunks) Append(trunk string, atMainLT uint64, payload, meta []byte) (string, uint64, error) {
	_ = atMainLT
	node, lt, _, err := t.appendMainWith(trunk, payload, meta, nil)
	return node, lt, err
}

func (t *Trunks) appendMainWith(trunk string, payload, meta []byte, extra map[string]uint64) (string, uint64, map[string]uint64, error) {
	unlockLineage := t.lockLineage(trunk)
	defer unlockLineage()

	endRead, err := t.beginTrackedRead()
	if err != nil {
		return "", 0, nil, err
	}
	defer endRead()
	branch, err := t.headKey(trunk)
	if err != nil {
		return "", 0, nil, err
	}
	x, release, err := t.borrowHotUntracked([]string{branch})
	if err != nil {
		return "", 0, nil, err
	}
	if t.testAppendBorrow != nil {
		t.testAppendBorrow()
	}
	lt, cursors, appendErr := x.AppendMainCursors(payload, meta, extra)
	_ = release()
	if appendErr != nil {
		return "", 0, nil, appendErr
	}
	return trunk, lt, cursors, nil
}

func (t *Trunks) AppendChannel(trunk, channel string, mainLT uint64, payload, meta []byte) (uint64, error) {
	return t.appendChannel(trunk, channel, mainLT, payload, meta, false)
}

func (t *Trunks) AppendChannelNew(trunk, channel string, mainLT uint64, payload, meta []byte) (uint64, error) {
	return t.appendChannel(trunk, channel, mainLT, payload, meta, true)
}

func (t *Trunks) appendChannel(trunk, channel string, mainLT uint64, payload, meta []byte, strict bool) (uint64, error) {
	unlockLineage := t.lockLineage(trunk)
	defer unlockLineage()
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return 0, err
	}
	defer endRead()
	branch, err := t.headKey(trunk)
	if err != nil {
		return 0, err
	}
	x, release, err := t.borrowHotUntracked([]string{branch})
	if err != nil {
		return 0, err
	}
	defer release()
	if mainLT == 0 {
		mainLT = mainTail(x) + 1
	}
	if strict {
		return x.AppendNew(channel, mainLT, payload, meta)
	}
	return x.Append(channel, mainLT, payload, meta)
}

func (t *Trunks) LatestChannelRecord(trunk, channel string, minMainLT uint64) (Record, bool, error) {
	unlockLineage := t.lockLineage(trunk)
	defer unlockLineage()
	endRead, err := t.beginTrackedRead()
	if err != nil {
		return Record{}, false, err
	}
	defer endRead()
	branch, err := t.headKey(trunk)
	if err != nil {
		return Record{}, false, err
	}
	x, release, err := t.borrowHotUntracked([]string{branch})
	if err != nil {
		return Record{}, false, err
	}
	defer release()
	return x.LatestChannelRecord(channel, minMainLT)
}

func (t *Trunks) WriteChannelThrough(trunk, channel string, idx uint64) error {
	x, err := t.Head(trunk)
	if err != nil {
		return err
	}
	defer x.Close()
	return x.WriteChannelThrough(channel, idx)
}

func (t *Trunks) SyncChannelThrough(trunk, channel string, idx uint64) error {
	x, err := t.Head(trunk)
	if err != nil {
		return err
	}
	defer x.Close()
	return x.SyncChannelThrough(channel, idx)
}
