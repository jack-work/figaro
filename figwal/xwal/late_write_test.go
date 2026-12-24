package xwal

import (
	"sync"
	"testing"
)

// A record can go into a hot store that was retired after the writer had
// borrowed it. The store was flushed only when its last borrow returned, so
// with one more reader in it the record stayed in the buffer: the
// write-through that follows looked into the new store and said yes, and the
// next append took the record's place. An answered record was lost.
func TestARecordWrittenIntoARetiredStoreIsNeverOverwritten(t *testing.T) {
	patch, _ := MapSetPatch([]string{"k"}, []byte(`"v"`))
	for _, row := range []struct {
		name    string
		channel string
		payload []byte
		write   func(t *testing.T, s *Store, tr string, main uint64) uint64
	}{
		{"an append that had borrowed it", "ir", []byte(`{"late":true}`), func(t *testing.T, s *Store, tr string, _ uint64) uint64 {
			var once sync.Once
			s.Trunks.testAppendBorrow = func() { once.Do(s.Trunks.retireHot) }
			defer func() { s.Trunks.testAppendBorrow = nil }()
			lt, err := s.Append(tr, "ir", 0, []byte(`{"late":true}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			return lt
		}},
		{"a view that writes several records, as a birth does", "ir", []byte(`{"late":true}`), func(t *testing.T, s *Store, tr string, main uint64) uint64 {
			x, err := s.Trunks.Head(tr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := x.Append("chalkboard", main+1, patch, nil); err != nil {
				t.Fatal(err)
			}
			s.Trunks.retireHot()
			lt, err := x.AppendMain([]byte(`{"late":true}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := x.Close(); err != nil {
				t.Fatal(err)
			}
			return lt
		}},
		{"a row, in a store that never opened the figaro's records", "chalkboard", patch, func(t *testing.T, s *Store, tr string, main uint64) uint64 {
			lt, err := s.Append(tr, "chalkboard", main, patch, nil)
			if err != nil {
				t.Fatal(err)
			}
			s.Trunks.retireHot()
			return lt
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			s := bufferedStore(t, dir)
			tr, err := s.SpawnUnderRoot()
			if err != nil {
				t.Fatal(err)
			}
			other, err := s.SpawnUnderRoot()
			if err != nil {
				t.Fatal(err)
			}
			main, err := s.Append(tr, "ir", 0, []byte(`{"i":0}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			s.Trunks.retireHot()
			reader, err := s.Trunks.Head(other)
			if err != nil {
				t.Fatal(err)
			}

			late := row.write(t, s, tr, main)
			if err := s.WriteChannelThrough(tr, row.channel, late); err != nil {
				t.Fatal(err)
			}
			keyedTo := uint64(0)
			if row.channel != "ir" {
				keyedTo = main
			}
			next, err := s.Append(tr, row.channel, keyedTo, row.payload, nil)
			if err != nil {
				t.Fatal(err)
			}
			if next != late+1 {
				t.Errorf("the next append got LT %d, the late record is at %d", next, late)
			}
			if err := reader.Close(); err != nil {
				t.Errorf("the reader's return: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("closing the store: %v", err)
			}

			again := bufferedStore(t, dir)
			defer again.Close()
			for _, lt := range []uint64{late, late + 1} {
				if _, payload, err := again.Read(tr, row.channel, lt); err != nil || string(payload) != string(row.payload) {
					t.Errorf("LT %d reads %s, %v", lt, payload, err)
				}
			}
		})
	}
}
