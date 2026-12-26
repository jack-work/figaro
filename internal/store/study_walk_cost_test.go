package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/provider"
)

// countedLog counts what a rendering asks of a log: its pages, the rows they
// bring (each one decoded whole), and the lookups.
type countedLog[T any] struct {
	arialog.Log[T]
	pages, rows, lookups, coords int
}

func (c *countedLog[T]) coordsAt(lt uint64) (arialog.Entry[T], bool) {
	c.coords++
	return c.Log.(coordsLog[T]).coordsAt(lt)
}

func (c *countedLog[T]) tailEnds(n int) (oldest, newest arialog.Entry[T], ok bool) {
	c.coords++
	return c.Log.(coordsLog[T]).tailEnds(n)
}

func (c *countedLog[T]) ReadPage(from, before uint64, n int) ([]arialog.Entry[T], int) {
	page, total := c.Log.ReadPage(from, before, n)
	c.pages++
	c.rows += len(page)
	return page, total
}

func (c *countedLog[T]) PeekTail() (arialog.Entry[T], bool) {
	c.pages++
	c.rows++
	return c.Log.PeekTail()
}

func (c *countedLog[T]) Lookup(lt uint64) (arialog.Entry[T], bool) {
	c.lookups++
	return c.Log.Lookup(lt)
}

func counted[T any](l *treeLog[T]) (*countedLog[T], func()) {
	inner := l.inner
	c := &countedLog[T]{Log: inner}
	l.inner = c
	return c, func() { l.inner = inner }
}

func (c longConversation) logs(t *testing.T) (ir *treeLog[message.Message], rows *treeLog[[]json.RawMessage]) {
	t.Helper()
	if _, err := c.b.OpenStudyDeltas(c.aria); err != nil {
		t.Fatal(err)
	}
	h, err := c.b.handle(c.aria)
	if err != nil {
		t.Fatal(err)
	}
	return h.ir, h.trans[studyRowsKey]
}

type longConversation struct {
	b     *XwalBackend
	aria  string
	forms []string
	rows  int
}

// aLongConversation has a record of the reader and one of the model by turns,
// each with a stamp of every form, and a row at one record in rowEvery: the
// shape of fe82fd3a (1,150 records, 5 studies, 147 rows, the first of 0.9 MB).
// The last row is one of 3 MB: what a figaro that had not spoken for weeks is
// told of a long queue form at its next prompt. A search that begins at the
// tail decodes it at every ask: 65 s in the wire run of 12-26.
func aLongConversation(t *testing.T, records, studies, rowEvery int) longConversation {
	t.Helper()
	b, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	c := longConversation{b: b, aria: newWatchers(t, b, 1)[0]}
	for range studies {
		id, _, err := b.CreateForm("", setPatch(map[string]string{"n": "0"}))
		if err != nil {
			t.Fatal(err)
		}
		c.forms = append(c.forms, id)
	}
	b.SetObservedForms(c.aria, c.forms)
	log, err := b.OpenFigIR(c.aria)
	if err != nil {
		t.Fatal(err)
	}
	for i := range records {
		fid := c.forms[i/rowEvery%studies]
		last := i == records-1
		moves := i%rowEvery == 0 || last
		if moves {
			if _, err := b.ApplyForm(fid, setPatch(map[string]string{"n": fmt.Sprint(i)})); err != nil {
				t.Fatal(err)
			}
		}
		msg := message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent("go on")}}
		if i%2 == 1 && !last {
			msg.Role = message.RoleOutput
		}
		e, err := log.Append(arialog.Entry[message.Message]{Payload: msg})
		if err != nil {
			t.Fatal(err)
		}
		if !moves {
			continue
		}
		size := 10_000
		if i == 0 {
			size = 900_000
		}
		if last {
			size = 3_000_000
		}
		raw, err := EncodeStudyRow(map[string]livedoc.FormDelta{fid + ".n": {
			Kind: livedoc.FormStudied, Event: livedoc.FormSet, Form: fid, Value: json.RawMessage(`"` + strings.Repeat("v", size) + `"`),
		}}, map[string]StudyWindowTold{fid: {Changes: 1, Patches: 1}})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.PutStudyRow(c.aria, e.LT, raw); err != nil {
			t.Fatal(err)
		}
		c.rows++
	}
	return c
}

type renderingCost struct {
	rows *countedLog[[]json.RawMessage]
	ir   *countedLog[message.Message]
	told int
	took time.Duration
}

func (c longConversation) renderAnew(t *testing.T) renderingCost {
	t.Helper()
	ir, rows := c.logs(t)
	entries := ir.Read()
	var cost renderingCost
	var undoRows, undoIR func()
	cost.rows, undoRows = counted(rows)
	cost.ir, undoIR = counted(ir)
	defer undoRows()
	defer undoIR()
	d := provider.NewDeriver(boundView{b: c.b, aria: c.aria}, nil)
	start := time.Now()
	for _, e := range entries {
		msg, _, ok := d.Next(e)
		if !ok {
			continue
		}
		cost.told += len(msg.StudyPatches)
		d.Commit(e, msg)
	}
	cost.took = time.Since(start)
	return cost
}

func TestRenderingAnewReadsEachRowOnce(t *testing.T) {
	for _, tc := range []struct{ records, studies int }{{1150, 5}, {1150, 20}, {3015, 5}, {6030, 5}} {
		t.Run(fmt.Sprintf("%d records, %d studies", tc.records, tc.studies), func(t *testing.T) {
			c := aLongConversation(t, tc.records, tc.studies, 8)
			got := c.renderAnew(t)
			t.Logf("%d rows: %d pages, %d rows decoded, %d lookups in the rows, %d in the records, told %d, %s",
				c.rows, got.rows.pages, got.rows.rows, got.rows.lookups, got.ir.lookups, got.told, got.took)
			if got.told != c.rows {
				t.Errorf("told %d of %d rows", got.told, c.rows)
			}
			if got.rows.rows != c.rows {
				t.Errorf("%d rows decoded, there are %d", got.rows.rows, c.rows)
			}
			if got.rows.lookups+got.ir.lookups != 0 {
				t.Errorf("%d and %d lookups", got.rows.lookups, got.ir.lookups)
			}
			if most := c.rows + tc.records; got.rows.pages > most {
				t.Errorf("%d pages asked, at most %d", got.rows.pages, most)
			}
			if got.took > 3*time.Second {
				t.Errorf("took %s", got.took)
			}
		})
	}
}

func TestALiveRecordReadsItsOwnRowAlone(t *testing.T) {
	c := aLongConversation(t, 400, 20, 4)
	log, rows := c.logs(t)
	read, undo := counted(rows)
	defer undo()
	d := provider.NewDeriver(boundView{b: c.b, aria: c.aria}, nil)
	for _, e := range log.Read() {
		if msg, _, ok := d.Next(e); ok {
			d.Commit(e, msg)
		}
	}
	read.pages, read.rows, read.lookups = 0, 0, 0
	for i := range 10 {
		if _, err := c.b.ApplyForm(c.forms[3], setPatch(map[string]string{"n": fmt.Sprintf("live %d", i)})); err != nil {
			t.Fatal(err)
		}
		e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent("on")}}})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := EncodeStudyRow(map[string]livedoc.FormDelta{c.forms[3] + ".n": {Kind: livedoc.FormStudied, Event: livedoc.FormSet, Form: c.forms[3], Value: json.RawMessage(`1`)}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.b.PutStudyRow(c.aria, e.LT, raw); err != nil {
			t.Fatal(err)
		}
		msg, _, _ := d.Next(e)
		if len(msg.StudyPatches[c.forms[3]]) != 1 {
			t.Fatalf("record %d is not told its own row", e.LT)
		}
		d.Commit(e, msg)
	}
	if read.rows != 10 || read.lookups != 0 || read.pages > 20 {
		t.Errorf("ten live records with 20 studies: %d rows decoded, %d pages, %d lookups; one row each is wanted", read.rows, read.pages, read.lookups)
	}
}

// A look-up finds the first, the last and every row between, over a fork and
// with records that have none, and nothing else, as written and after the
// store is opened again. Figwal's own map serves every row here, so what goes
// to the search by halves are the misses; it can not make one of them a hit.
func TestALookupThatMissesReadsNoWholeLog(t *testing.T) {
	root := t.TempDir()
	b, err := NewXwalBackend(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]map[uint64]bool{}
	grow := func(aria string, records int, rowEvery int) {
		t.Helper()
		log, err := b.OpenFigIR(aria)
		if err != nil {
			t.Fatal(err)
		}
		for i := range records {
			e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput}})
			if err != nil {
				t.Fatal(err)
			}
			if rowEvery == 0 || i%rowEvery != 0 {
				continue
			}
			if err := b.PutStudyRow(aria, e.LT, json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
			held[aria][e.LT] = true
		}
	}
	fork := func(parent string) string {
		t.Helper()
		child, _, err := b.ForkWith(parent, 0, setPatch(map[string]string{"mantra": "child"}))
		if err != nil {
			t.Fatal(err)
		}
		held[child] = map[uint64]bool{}
		for lt := range held[parent] {
			held[child][lt] = true
		}
		return child
	}
	bare := newWatchers(t, b, 1)[0]
	held[bare] = map[uint64]bool{}
	grow(bare, 20, 0)
	child := fork(bare)
	grow(child, 41, 3)
	grandchild := fork(child)
	grow(grandchild, 30, 4)
	unserved := 0
	look := func(when string) {
		t.Helper()
		for _, aria := range []string{bare, child, grandchild} {
			log, err := b.OpenStudyDeltas(aria)
			if err != nil {
				t.Fatal(err)
			}
			x, err := b.store.openNode(aria)
			if err != nil {
				t.Fatal(err)
			}
			for lt := uint64(1); lt < 120; lt++ {
				if _, ok, _ := x.Lookup(chanUI, lt); !ok && held[aria][lt] {
					unserved++
				}
				if got, ok := log.Lookup(lt); ok != held[aria][lt] || ok && got.FigaroLT != lt {
					t.Errorf("%s, lookup of %d: found %v (record %d), held %v", when, lt, ok, got.FigaroLT, held[aria][lt])
				}
			}
			x.Close()
		}
	}
	look("as written")
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if b, err = NewXwalBackend(root, 0); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	look("opened again")
	t.Logf("%d rows figwal's own map did not serve", unserved)
}

// Asking where the rows end, or which row is the next one, decodes none: the
// daemon asks it at every append, and the last row can hold megabytes.
func TestAskingForThePlaceOfARowDecodesNone(t *testing.T) {
	c := aLongConversation(t, 200, 3, 4)
	_, rows := c.logs(t)
	read, undo := counted(rows)
	defer undo()
	tail := c.b.StudySealedThrough(c.aria)
	if read.rows != 0 || read.coords == 0 {
		t.Errorf("the place of the last row: %d rows decoded, %d places asked", read.rows, read.coords)
	}
	got := StudyRowsBetween(rows, tail-1, tail)
	if len(got) != 1 || got[0].FigaroLT != tail || read.rows != 1 {
		t.Errorf("one row asked for: %d given, %d decoded", len(got), read.rows)
	}
}
