package store

import (
	"bytes"
	"encoding/json"
	"fmt"
)

var targetAriaToken = []byte(`"` + targetAriaKey + `"`)

func (b *XwalBackend) ScanRoleForms() (map[string]string, error) {
	out := map[string]string{}
	for _, f := range b.Forms() {
		target, err := b.roleTargetOnDisk(f.ID)
		if err != nil {
			return nil, fmt.Errorf("role scan: form %s: %w", f.ID, err)
		}
		if target != "" {
			out[f.ID] = target
		}
	}
	return out, nil
}

func (b *XwalBackend) roleTargetOnDisk(formID string) (string, error) {
	if _, ok := legacyLibrettoSource(formID); ok {
		return "", nil
	}
	b.mu.Lock()
	open := b.forms[formID]
	fault := b.roleScanFault[formID]
	b.mu.Unlock()
	if fault != nil {
		return "", fault
	}
	if open != nil {
		if v := open.Read().Snapshot.Lookup(targetAriaKey); v != nil {
			return *v, nil
		}
		return "", nil
	}
	xw, err := b.store.openNode(formID)
	if err != nil {
		return "", err
	}
	defer xw.Close()
	if err := xw.OpenChannel(chanForm); err != nil {
		return "", err
	}
	first, last, _ := xw.ChannelBounds(chanForm)
	if last == 0 {
		return "", nil
	}
	if first == 0 {
		first = 1
	}
	target := ""
	header, segBase, err := xw.SegmentHeaderAt(chanForm, last)
	if err == nil && segBase > 1 {
		target, err = watermarkTarget(header)
		first = max(first, segBase)
	}
	if err != nil {
		_ = xw.Close()
		return b.roleTargetInForm(formID)
	}
	for lt := first; lt <= last; lt++ {
		rec, err := xw.ReadAt(chanForm, lt)
		if err != nil {
			return "", err
		}
		if !bytes.Contains(rec.Payload, targetAriaToken) {
			continue
		}
		var r formRecord
		if err := json.Unmarshal(rec.Payload, &r); err != nil {
			return "", err
		}
		if t, spoke := targetOf(r.Patch); spoke {
			target = t
		}
	}
	return target, nil
}

func (b *XwalBackend) roleTargetInForm(formID string) (string, error) {
	snap, err := b.FormState(formID)
	if err != nil {
		return "", err
	}
	return listedValue(snap, targetAriaKey), nil
}

func watermarkTarget(header []byte) (string, error) {
	if len(header) == 0 {
		return "", errFormStartLost
	}
	snap, _, err := decodeFormWatermark(header)
	if err != nil {
		return "", err
	}
	return listedValue(snap, targetAriaKey), nil
}

func (b *XwalBackend) StaleRoleIndexForTest(formID, target string) {
	b.roleNoted(formID, target)
	b.dropForm(formID)
}

func (b *XwalBackend) FailRoleScanForTest(formID string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.roleScanFault == nil {
		b.roleScanFault = map[string]error{}
	}
	b.roleScanFault[formID] = err
}
