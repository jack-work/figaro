package store

import (
	"encoding/json"
	"errors"
	"io/fs"
	"testing"

	"github.com/jack-work/figaro/api/livedoc"
)

type legacyStudier struct {
	b            *XwalBackend
	aria, source string
}

func newLegacyStudier(t *testing.T) legacyStudier {
	t.Helper()
	b, err := NewXwalBackend(t.TempDir(), legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.closeLegacyReaders(); b.Close() })
	s := legacyStudier{b: b, aria: newWatchers(t, b, 1)[0]}
	if s.source, _, err = b.CreateForm("", setPatch(map[string]string{"brief": "b"})); err != nil {
		t.Fatal(err)
	}
	writeLegacyLibretto(t, b, s.source)
	return s
}

func (s legacyStudier) stamp(t *testing.T, version uint64) {
	t.Helper()
	stampLegacy(t, s.b, s.aria, map[string]uint64{legacyCursorPrefix + s.source: version})
}

func (s legacyStudier) rows(t *testing.T) []StudyRow {
	t.Helper()
	log, err := s.b.OpenStudyDeltas(s.aria)
	if err != nil {
		t.Fatal(err)
	}
	var rows []StudyRow
	for _, e := range log.Read() {
		row, err := DecodeStudyRow(json.RawMessage(e.Payload[0]))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func (s legacyStudier) resynced(r StudyRow) bool {
	return r.Deltas[livedoc.ResyncPath(s.source)].Event == livedoc.FormResync
}

// A killed daemon leaves stamps above the last record of the libretto. What
// the libretto still holds is told, and the row says that it is not all.
func TestAWindowPastTheLibrettosEndIsToldAndMarked(t *testing.T) {
	s := newLegacyStudier(t)
	head, _ := librettoState(t, s.b, s.source)
	if head < 2 {
		t.Fatalf("fixture: the libretto ends at %d", head)
	}
	s.stamp(t, head-1)
	s.stamp(t, head+3)
	s.stamp(t, head+5)
	if _, err := s.b.materializeLegacyAria(s.aria); err != nil {
		t.Fatal(err)
	}
	rows := s.rows(t)
	if len(rows) != 3 {
		t.Fatalf("%d rows for three stamped records", len(rows))
	}
	if s.resynced(rows[0]) || !s.resynced(rows[1]) || !s.resynced(rows[2]) {
		t.Errorf("marked %v %v %v, want the two past the end alone", s.resynced(rows[0]), s.resynced(rows[1]), s.resynced(rows[2]))
	}
}

func TestAFirstWindowPastTheLibrettosEndHoldsItsLastState(t *testing.T) {
	s := newLegacyStudier(t)
	head, _ := librettoState(t, s.b, s.source)
	s.stamp(t, head+1)
	if _, err := s.b.materializeLegacyAria(s.aria); err != nil {
		t.Fatal(err)
	}
	rows := s.rows(t)
	if len(rows) != 1 || !s.resynced(rows[0]) || len(rows[0].Deltas) < 2 {
		t.Fatalf("rows %+v, want one with the state and the mark", rows)
	}
}

// One record nobody can read costs its own row, not those of the records
// before it: the libretto they come from is collected behind the conversion.
func TestTheRowsBeforeAnUnreadableRecordAreKept(t *testing.T) {
	s := newLegacyStudier(t)
	head, _ := librettoState(t, s.b, s.source)
	s.stamp(t, head)
	var records []legacyRecord
	if err := s.b.rawIR(s.aria, collectLegacyRecords(&records)); err != nil {
		t.Fatal(err)
	}
	broken := &fs.PathError{Op: "read", Path: "segment", Err: errors.New("input/output error")}
	_, err := s.b.materializeReadRecords(s.aria, records, broken)
	if !errors.Is(err, broken) {
		t.Errorf("the unreadable record is not named: %v", err)
	}
	if rows := s.rows(t); len(rows) != 1 {
		t.Errorf("%d rows, want the one before the unreadable record", len(rows))
	}
}

// The keys a figaro asked for are in its own form. When that form cannot be
// read at a record, no value is shown there, only that something was told.
func TestARecordWhoseOwnFormCannotBeReadIsMarkedWithoutValues(t *testing.T) {
	s := newLegacyStudier(t)
	head, _ := librettoState(t, s.b, s.source)
	s.stamp(t, head-1)
	s.stamp(t, head)
	var records []legacyRecord
	if err := s.b.rawIR(s.aria, collectLegacyRecords(&records)); err != nil {
		t.Fatal(err)
	}
	for i := range records {
		if records[i].stamped[s.source] == head-1 {
			records[i].form = 1 << 40
		}
	}
	if _, err := s.b.materializeLegacyRecords(s.aria, records); err != nil {
		t.Fatal(err)
	}
	rows := s.rows(t)
	if len(rows) != 2 || !s.resynced(rows[0]) || len(rows[0].Deltas) != 1 || s.resynced(rows[1]) {
		t.Fatalf("rows %+v, want a bare mark and then an ordinary row", rows)
	}
}
