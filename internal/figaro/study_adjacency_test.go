package figaro_test

// No out-of-band IR record may land between a tool_use and its results: a
// study mark encodes to a user message, and a provider refuses the displaced
// shape. The mark rides the inbox so it lands at a round boundary.

import (
	"encoding/json"
	"github.com/jack-work/figaro/api/form"
	"testing"
	"time"

	"github.com/jack-work/figaro/internal/store"
	"github.com/stretchr/testify/require"
)

func TestStudyMarkCannotLandInsideARound(t *testing.T) {
	entered, gate := newGate()
	prov := &gateProvider{name: "gate", entered: entered, gate: gate}
	a, backend, id := fuzzAgent(t, prov, nil)
	ch, unsub := subscribeChan(a)
	defer unsub()

	formID, _, err := backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"brief": json.RawMessage(`"observed"`)}, nil))
	require.NoError(t, err)

	submitPrompt(a, "the long turn")
	awaitEntered(t, entered) // the round is genuinely in flight

	studyMarks := func() int {
		lg, err := backend.OpenFigIR(id)
		require.NoError(t, err)
		n := 0
		for _, e := range lg.Read() {
			if e.Payload.Study != nil {
				n++
			}
		}
		return n
	}
	require.Equal(t, 0, studyMarks(), "a mark existed before the study")

	if _, err := a.Study(formID, nil); err != nil {
		t.Fatalf("study while a round is in flight: %v", err)
	}

	// While the round is parked the mark must not be in the IR; held long enough
	// that a direct append would have landed.
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		require.Equal(t, 0, studyMarks(),
			"a study mark landed INSIDE a provider round: it will displace a tool_result")
		time.Sleep(10 * time.Millisecond)
	}

	// The bound form took the study immediately: the mark is narration, the declaration is the mechanism.
	studies := a.StudyList()
	require.Contains(t, studies, formID, "the study was not declared while the turn ran")

	openGate(gate, 1)
	awaitTurnDone(t, ch)

	require.Eventually(t, func() bool { return studyMarks() == 1 },
		3*time.Second, 5*time.Millisecond,
		"the mark never arrived after the round boundary")
}

// The bound form is authoritative and the study index derives from it; they
// agree the moment the verb returns.
func TestStudyEntersTheStudyIndex(t *testing.T) {
	entered, gate := newGate()
	prov := &gateProvider{name: "gate", entered: entered, gate: gate}
	a, backend, _ := fuzzAgent(t, prov, nil)

	formID, _, err := backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"brief": json.RawMessage(`"observed"`)}, nil))
	require.NoError(t, err)

	ix, ok := backend.(interface {
		StudyIndexOf(string) (store.StudyIndex, error)
		ReconcileStudyIndex() store.StudyIndexAudit
	})
	require.True(t, ok, "the xwal backend should carry the study index")
	studiers := func() int {
		got, err := ix.StudyIndexOf(formID)
		require.NoError(t, err)
		n := 0
		for _, e := range got.Studiers {
			if !e.Dropped {
				n++
			}
		}
		return n
	}

	if _, err := a.Study(formID, nil); err != nil {
		t.Fatal(err)
	}
	require.Equal(t, 1, studiers(), "study did not enter the index")
	if _, err := a.Study(formID, nil); err != nil {
		t.Fatal(err)
	}
	require.Equal(t, 1, studiers(), "a repeated study entered twice")
	audit := ix.ReconcileStudyIndex()
	require.Zero(t, audit.Added+audit.Removed, "the sweep disagreed with the verb: %+v", audit)

	if _, err := a.Drop(formID); err != nil {
		t.Fatal(err)
	}
	require.Equal(t, 0, studiers(), "drop did not leave the index")
	audit = ix.ReconcileStudyIndex()
	require.Zero(t, audit.Added+audit.Removed, "after a drop the sweep disagreed: %+v", audit)
}
