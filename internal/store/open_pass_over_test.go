//go:build !windows

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

const damageMark = "zz-damage-me"

func damageMarked(t *testing.T, dir string) {
	t.Helper()
	hit := 0
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		raw, _ := os.ReadFile(p)
		if at := bytes.Index(raw, []byte(damageMark)); at >= 0 {
			hit++
			raw[at] ^= 0x01
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	})
	if hit == 0 {
		t.Fatal("no file holds the mark")
	}
}

func markForm(t *testing.T, b *XwalBackend, id string) {
	t.Helper()
	for _, v := range []string{damageMark, "valid after it"} {
		if _, err := b.ApplyForm(id, setPatch(map[string]string{"zzmark": v})); err != nil {
			t.Fatal(err)
		}
	}
}

func markConversation(t *testing.T, b *XwalBackend, id string) {
	t.Helper()
	for _, text := range []string{damageMark, "valid after it"} {
		payload, _ := json.Marshal(message.Message{Role: message.RoleOutput, Content: []message.Content{{Text: text}}})
		if _, _, _, err := b.store.trunks.AppendCursors(id, payload, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func markLibretto(t *testing.T, b *XwalBackend, source string) {
	t.Helper()
	patchLibretto(t, b, source, map[string]string{"zzmark": `"` + damageMark + `"`})
	patchLibretto(t, b, source, map[string]string{"zzmark": `"valid after it"`})
}

func patchLibretto(t *testing.T, b *XwalBackend, source string, set map[string]string) {
	t.Helper()
	lib, err := OpenForm(&stumpFormLog{store: b.store, stump: legacyLibrettoPrefix + trimSigil(source)})
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	raw := map[string]json.RawMessage{}
	for k, v := range set {
		raw[k] = json.RawMessage(v)
	}
	if _, _, err := lib.ApplyEffectPrivileged(form.Build(form.Snapshot{}, raw, nil), 0); err != nil {
		t.Fatal(err)
	}
}

func asAnOlderStore(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(studyIndexRoot(dir)); err != nil {
		t.Fatal(err)
	}
	f, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.LibrettosOut, f.Inherited, f.Applied, f.StoreVersion = false, false, nil, closedGeneration
	if err := writeSchema(dir, f); err != nil {
		t.Fatal(err)
	}
}

// 0.104 keeps a damaged figaro closed by itself and runs. The first open
// after the upgrade walks every one of them and must do the same.
func TestTheUpgradeOpensOverOneDamagedFigaroOrForm(t *testing.T) {
	declare := func(t *testing.T, b *XwalBackend, w, source string) {
		if _, err := b.StudyForm(w, source, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		damage   func(t *testing.T, b *XwalBackend, fx legacyFixture, w string)
		source   int
		wantHusk bool
		closed   bool
		unmarked bool
		shared   bool
	}{
		{name: "the conversation of a studier", wantHusk: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) {
				declare(t, b, w, fx.live[0])
				markConversation(t, b, w)
			}},
		{name: "the bound form of a studier its libretto names", wantHusk: true, closed: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) {
				declare(t, b, w, fx.live[0])
				patchLibretto(t, b, fx.live[0], map[string]string{legacyLibrettoRefsKey: `["` + w + `"]`})
				markForm(t, b, w)
			}},
		{name: "the bound form of a studier only its own stamps name", wantHusk: true, closed: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) {
				declare(t, b, w, fx.live[0])
				v, _ := librettoState(t, b, fx.live[0])
				stampLegacy(t, b, w, map[string]uint64{legacyCursorPrefix + fx.live[0]: v})
				markForm(t, b, w)
			}},
		{name: "nothing but a stamp past the head of its libretto", wantHusk: true, unmarked: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) {
				declare(t, b, w, fx.live[0])
				v, _ := librettoState(t, b, fx.live[0])
				stampLegacy(t, b, w, map[string]uint64{legacyCursorPrefix + fx.live[0]: v + 50})
			}},
		{name: "the study rows of a studier", wantHusk: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) {
				declare(t, b, w, fx.live[0])
				v, _ := librettoState(t, b, fx.live[0])
				rows, err := b.OpenStudyDeltas(w)
				if err != nil {
					t.Fatal(err)
				}
				for _, text := range []string{damageMark, "valid after it"} {
					payload, _ := json.Marshal(message.Message{Role: message.RoleOutput})
					_, lt, _, err := b.store.trunks.AppendCursors(w, payload, nil, map[string]uint64{legacyCursorPrefix + fx.live[0]: v})
					if err != nil {
						t.Fatal(err)
					}
					row, _ := json.Marshal(map[string]string{"text": text})
					if _, err := rows.Append(arialog.Entry[[]json.RawMessage]{FigaroLT: lt, Payload: []json.RawMessage{row}}); err != nil {
						t.Fatal(err)
					}
				}
			}},
		{name: "the bound form of a fork",
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) {
				_, child, err := b.Fork(w)
				if err != nil {
					t.Fatal(err)
				}
				markForm(t, b, child)
			}},
		{name: "the bound form of a figaro that studies nothing", closed: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) { markForm(t, b, w) }},
		{name: "the libretto of a form that lives", shared: true, wantHusk: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) {
				declare(t, b, w, fx.live[0])
				markLibretto(t, b, fx.live[0])
			}},
		{name: "the libretto of a deleted form", shared: true,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) { markLibretto(t, b, fx.dead) }},
		{name: "a studied form", shared: true, source: 1,
			damage: func(t *testing.T, b *XwalBackend, fx legacyFixture, w string) { markForm(t, b, fx.live[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var w string
			fx := buildLegacyStore(t, dir, func(b *XwalBackend, fx legacyFixture) {
				w = newWatchers(t, b, 1)[0]
				tc.damage(t, b, fx, w)
			})
			asAnOlderStore(t, dir)
			if !tc.unmarked {
				damageMarked(t, dir)
			}
			for range 2 {
				b, err := NewXwalBackend(dir, legacySegment)
				if err != nil {
					t.Fatalf("one damaged figaro or form stopped the open for all: %v", err)
				}
				b.Close()
			}
			b, err := NewXwalBackend(dir, legacySegment)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			if f, _ := readSchema(dir); !f.LibrettosOut || !f.Inherited || f.StoreVersion != storeVersion {
				t.Fatalf("the open did not record its steps: %+v", f)
			}
			if _, err := b.FormState(w); (err != nil) != tc.closed {
				t.Fatalf("the studier's bound form reads with %v, want it closed %v", err, tc.closed)
			}
			if _, err := b.OpenFigIR(fx.aria); err != nil {
				t.Fatalf("a figaro nothing happened to does not open: %v", err)
			}
			if !tc.shared {
				requireFolded(t, fx, b)
			}
			for _, id := range []string{fx.aria, fx.live[2]} {
				if _, err := b.ApplyForm(id, setPatch(map[string]string{"written": "after"})); err != nil {
					t.Fatalf("%s takes no write after the upgrade: %v", id, err)
				}
			}
			b.ReconcileStudyIndex()
			src := fx.live[tc.source]
			if e, held, err := b.studyEntry(src, w); err != nil || held != tc.wantHusk {
				t.Fatalf("the damaged studier's entry %+v held %v (%v), want held %v", e, held, err, tc.wantHusk)
			}
		})
	}
}

func TestAnOpenPassesOverOneDamagedCursorFile(t *testing.T) {
	dir := t.TempDir()
	fx := buildLegacyStore(t, dir)
	b, err := NewXwalBackend(dir, legacySegment)
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	if err := os.WriteFile(legacyCursorsPath(dir, fx.live[0]), []byte(`[{"libretto":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err = NewXwalBackend(dir, legacySegment); err != nil {
		t.Fatalf("one damaged cursor file stopped the open: %v", err)
	}
	defer b.Close()
	if v, ok := b.store.legacySource(fx.live[0], 5); ok {
		t.Fatalf("a stamp whose cursors are lost reads as the form's version %d", v)
	}
}

func TestAnUpgradeStillStopsOnAFullDisk(t *testing.T) {
	for _, whole := range []error{errNotWritten, ErrFormUnavailable, syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS, syscall.EMFILE, syscall.ENFILE, ErrClosed, context.Canceled} {
		if passOver("row", "id", fmt.Errorf("wrapped: %w", whole)) == nil {
			t.Fatalf("%v is passed over as the damage of one figaro", whole)
		}
	}
}

func TestAnUpgradeStopsOnADiskThatRefusesARegister(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	be.dropForm(src)
	be.wrapPresent = func(p *presentFile) PresentStore { return brokenDisk{p} }
	t.Cleanup(func() { be.wrapPresent = nil })
	if err := be.putStudyEntry(src, w, StudyEntry{}); err == nil || passOver("row", src, err) == nil {
		t.Fatalf("a register the disk refused (%v) is passed over as one damaged form", err)
	}
}

// A caller may leave the channel out: the offset names the damage.
// A damaged record that forks read through is their history too. The release
// refuses it and names them, and leaves every one of them as it was.
// The steps of the open are written down as done for all: a figaro they
// passed over gets them when it reads again, before the reconcile takes the
// studies it cannot read for none.
