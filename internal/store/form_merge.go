package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/disk"
	"github.com/jack-work/figaro/figwal/xwal"
)

const mergedGeneration = foldedGeneration + 1

var errMergeChangesState = errors.New("form merge: the net patch does not lead to the state the patches lead to")

type formMerger struct {
	snap form.Snapshot
	seqs map[string]uint64
	run  *formRun
}

type formRun struct {
	before form.Snapshot
	by     formRecord
	raised map[string]uint64
}

func beginFormMerge(state []byte) (xwal.PatchMerger, error) {
	snap, seqs, err := decodeFormWatermark(state)
	if err != nil {
		return nil, err
	}
	return &formMerger{snap: snap, seqs: seqs}, nil
}

func (m *formMerger) apply(raw []byte) (formRecord, error) {
	var rec formRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, err
	}
	m.seqs = rec.raise(m.seqs)
	m.snap = m.snap.Apply(rec.Patch)
	return rec, nil
}

func (m *formMerger) Pass(raw []byte) error {
	_, err := m.apply(raw)
	return err
}

func (m *formMerger) Add(raw []byte) error {
	before := m.snap
	rec, err := m.apply(raw)
	if err != nil {
		return err
	}
	by := formRecord{Principal: rec.Principal, Aria: rec.Aria, Roles: rec.Roles}
	if m.run == nil {
		m.run = &formRun{before: before, by: by}
	} else if m.run.by.Principal != by.Principal || m.run.by.Aria != by.Aria || !slices.Equal(m.run.by.Roles, by.Roles) {
		m.run.by = formRecord{}
	}
	m.run.raised = rec.raise(m.run.raised)
	return nil
}

func (m *formMerger) Net() ([]byte, error) {
	run := m.run
	m.run = nil
	merged := run.by
	merged.Patch, merged.Seqs = m.snap.Diff(run.before), run.raised
	if err := sameState(run.before.Apply(merged.Patch), m.snap); err != nil {
		return nil, err
	}
	return json.Marshal(merged)
}

func sameState(got, want form.Snapshot) error {
	a, err := got.MarshalJSON()
	if err != nil {
		return err
	}
	b, err := want.MarshalJSON()
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return errMergeChangesState
	}
	return nil
}

type FormMerge struct {
	ID       string
	Pins     int
	Segments int
	Versions uint64
	Bytes    int64
}

func (b *XwalBackend) MergeForms(ctx context.Context, dryRun bool, pace time.Duration) ([]FormMerge, error) {
	t := b.store.trunks
	nodes := t.Nodes()
	keys := make([]string, 0, len(nodes))
	for key, n := range nodes {
		if n.Kind == "form" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var out []FormMerge
	var errs error
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return out, errors.Join(errs, err)
		}
		if ok, err := t.MayRetain(key, chanForm); err != nil || !ok {
			errs = errors.Join(errs, err)
			continue
		}
		m, err := b.mergeForm(ctx, key, dryRun)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("form %s: %w", m.ID, err))
		}
		if m.Segments > 0 {
			out = append(out, m)
		}
		if pace > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(pace):
			}
		}
	}
	return out, errs
}

func (b *XwalBackend) mergeForm(ctx context.Context, key string, dryRun bool) (FormMerge, error) {
	m := FormMerge{ID: b.trunkOf(key)}
	if b.inDoubt(m.ID) {
		return m, nil
	}
	head, ok := b.store.formTail(m.ID)
	if !ok {
		return m, nil
	}
	snap, ok := b.headState(key)
	if !ok {
		return m, nil
	}
	below, ok := b.mergeableBelow(key, snap, head)
	if !ok {
		return m, nil
	}
	pins, ok, err := b.readVersions(m.ID, snap)
	if err != nil || !ok {
		return m, err
	}
	r, err := b.store.trunks.MergeSealed(key, chanForm, xwal.MergeOptions{
		Below: below, Pins: pins, DryRun: dryRun, Before: b.stampMergedGeneration, GoOn: ctx.Err,
	})
	m.Pins, m.Segments, m.Versions, m.Bytes = len(r.Pins), r.Segments, r.Versions, r.Saved
	return m, err
}

func (b *XwalBackend) mergeableBelow(key string, snap form.Snapshot, head uint64) (uint64, bool) {
	hist, err := form.ParseHistory(HistoryOf(snap))
	if err != nil || hist.Full || hist.Last >= head {
		return 0, false
	}
	mode := RetentionModeOf(snap)
	if mode == "" {
		mode = *retentionDefault.Load()
	}
	if mode == RetentionNone && !hist.Studied && hist.Last == 0 {
		return 0, false
	}
	below := head - hist.Last
	if keep := HistoryKeepOf(snap); keep > 0 && !form.RuntimeHas(snap, TombstoneKey) {
		kept, ok := b.firstRecordSince(key, retentionClock().Add(-keep))
		if !ok {
			return 0, false
		}
		below = min(below, kept)
	}
	return below, below > 1
}

func (b *XwalBackend) readVersions(source string, snap form.Snapshot) (pins []uint64, ok bool, err error) {
	ix, err := b.keptStudyIndexOf(source)
	if err != nil {
		return nil, false, nil
	}
	for studier, e := range ix.Studiers {
		if e.From == 0 {
			return nil, false, nil
		}
		told, err := b.untoldWindowsOf(sourceID(b, studier), source)
		if err != nil {
			return nil, false, fmt.Errorf("what %s was shown: %w", studier, err)
		}
		pins = append(append(pins, e.From), told...)
	}
	for v := range MarksOf(snap) {
		pins = append(pins, v)
	}
	return append(pins, checkpointVersions(checkpointDirOf(b.store.root, source))...), true, nil
}

const stampPage = 64

func (b *XwalBackend) untoldWindowsOf(studier, source string) ([]uint64, error) {
	if err := b.refuseUnreadableChannel(studier, chanIR); err != nil {
		return nil, err
	}
	var rowsThrough uint64
	if row, ok := newXwalLog[json.RawMessage](b.store, studier, chanUI, false).PeekTail(); ok {
		rowsThrough = row.FigaroLT
	}
	stamps := newXwalLog[studyStampsOnly](b.store, studier, chanIR, true)
	var pins []uint64
	for before := ^uint64(0); ; {
		page, _ := stamps.ReadPage(0, before, stampPage)
		for _, e := range slices.Backward(page) {
			v, stamped := e.StudyVersions[source]
			if !stamped || v == 0 {
				continue
			}
			pins = append(pins, v)
			if e.LT <= rowsThrough {
				return pins, nil
			}
		}
		if len(page) < stampPage {
			return pins, nil
		}
		before = page[0].LT
	}
}

func (b *XwalBackend) stampMergedGeneration() error {
	f, err := readSchema(b.root)
	if err != nil || f.StoreVersion >= mergedGeneration {
		return err
	}
	f.StoreVersion = mergedGeneration
	f.Downgrade = "restore a copy made before [store] merge was turned on"
	if err := writeSchema(b.root, f); err != nil {
		return err
	}
	slog.Info("store generation raised: form history is being merged", "root", b.root, "to", mergedGeneration)
	return syncFileAndDir(filepath.Join(b.root, schemaFileName))
}

func syncFileAndDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return disk.SyncDir(filepath.Dir(path))
}
