package formdelta

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

// On 12-06 a cold attend of a figaro studying a 40,000-key board with a
// 38,000-record history held the whole history at once: 146 MB live under
// one PerRecord. A long span is read one record's window at a time.
func TestALongStudiedSpanIsReadWindowByWindowWithTheSameDeltas(t *testing.T) {
	be := backend(t)
	src, _, err := be.CreateForm("", patchOf(map[string]string{"k0": `"start"`}))
	if err != nil {
		t.Fatal(err)
	}
	aria, _, err := be.ForkWith("", 0, patchOf(map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(aria, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(aria, decl.Studies)
	lib, err := be.Libretto(src)
	if err != nil {
		t.Fatal(err)
	}
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	appendRecord(t, log, message.RoleInput)
	for turn := 0; turn < 12; turn++ {
		var v uint64
		for p := 0; p < 5; p++ {
			set := map[string]json.RawMessage{fmt.Sprintf("k%d", (turn*5+p)%7): json.RawMessage(fmt.Sprintf(`"t%d p%d"`, turn, p))}
			var drop []string
			if p == 4 {
				drop = []string{fmt.Sprintf("k%d", turn%7)}
			}
			if v, err = be.ApplyForm(src, form.Build(form.Snapshot{}, set, drop)); err != nil {
				t.Fatal(err)
			}
			waitFold(t, lib, v)
		}
		appendRecord(t, log, message.RoleOutput)
	}
	entries := log.Read()

	preloaded := PerRecord(be, aria, entries)
	if len(preloaded) < 12 {
		t.Fatalf("fixture: %d records carry deltas, want at least 12", len(preloaded))
	}
	defer func(was uint64) { studiedPreloadPatches = was }(studiedPreloadPatches)
	studiedPreloadPatches = 4
	sf := openStudied(be, src, versionSpan{minAfter: 0, maxUpTo: lib.At(), seen: true})
	if sf.complete || sf.patches != nil {
		t.Fatalf("a span of %d patches over a preload bound of 4 was preloaded (%d patches held)", lib.At(), len(sf.patches))
	}
	windowed := PerRecord(be, aria, entries)
	if !reflect.DeepEqual(preloaded, windowed) {
		t.Fatalf("window-by-window deltas differ from the preloaded ones:\npreloaded %v\nwindowed  %v", preloaded, windowed)
	}
}
