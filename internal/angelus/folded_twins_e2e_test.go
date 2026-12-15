package angelus_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
)

// encoding/json matches a field by any key that folds to its name (case, ſ
// for s, the Kelvin sign for k) and keeps the last. Two such keys in one
// object let a rewrite between guard and hub change which one wins, so the
// endpoint refuses them before any guard reads the params.
func TestTheEndpointRefusesTwoKeysThatFoldToOneField(t *testing.T) {
	q := newQuaTraceRig(t)
	mantra := `{"patch":{"object":{"set":{"mantra":"x"}}}}`
	patch := `{"object":{"set":{"mantra":"x"}}}`
	for name, c := range map[string]struct {
		method string
		body   string
	}{
		"qua form and FORM":       {rpc.MethodQua, `"text":"hi","form":` + mantra + `,"FORM":` + mantra},
		"qua form twice":          {rpc.MethodQua, `"text":"hi","form":` + mantra + `,"form":` + mantra},
		"qua text and TEXT":       {rpc.MethodQua, `"text":"hi","TEXT":"ho"`},
		"qua traceparent folded":  {rpc.MethodQua, `"text":"hi","traceparent":"a","TraceParent":"b"`},
		"qua images and imageſ":   {rpc.MethodQua, `"text":"hi","images":[],"imageſ":[]`},
		"qua patch and PATCH":     {rpc.MethodQua, `"text":"hi","form":{"patch":` + patch + `,"PATCH":` + patch + `}`},
		"qua outfits and outfitſ": {rpc.MethodQua, `"text":"hi","form":{"outfits":["mock"],"outfitſ":["seatfull"]}`},
		"qua twins inside Form":   {rpc.MethodQua, `"text":"hi","Form":{"context":{},"CONTEXT":{}}`},
		"set patch and PATCH":     {rpc.MethodSet, `"patch":` + patch + `,"PATCH":` + patch},
		"set if_version folded":   {rpc.MethodSet, `"patch":` + patch + `,"if_version":1,"if_verſion":0`},
		"set Kelvin-sign twin":    {rpc.MethodSet, `"patch":` + patch + `,"ask":"a","\u212aEY":1,"key":2`},
		"escaped twin":            {rpc.MethodSet, `"patch":` + patch + `,"\u0050ATCH":` + patch},
	} {
		for _, who := range []string{"owner", "guest"} {
			ctx := asOwner()
			if who == "guest" {
				ctx = as("user", "guest")
			}
			raw := json.RawMessage(`{"figaro_id":"` + q.aria + `",` + c.body + `}`)
			_, err := q.r.h[c.method](ctx, raw)
			if err == nil || !strings.Contains(err.Error(), "name one field") {
				t.Errorf("%s from the %s: err = %v, want a refusal of the twin keys", name, who, err)
			}
		}
	}
}

func TestTheEndpointStillTakesDistinctKeys(t *testing.T) {
	q := newQuaTraceRig(t)
	raw := json.RawMessage(`{"figaro_id":"` + q.aria + `","text":"hi","form":{"patch":{"object":{"set":{"mantra":"x"}}},"outfits":["mock"]}}`)
	if _, err := q.r.h[rpc.MethodQua](as("user", "guest"), raw); err != nil {
		t.Fatal(err)
	}
	q.turnTrace(t)
}
