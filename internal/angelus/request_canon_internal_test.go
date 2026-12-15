package angelus

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

func TestTheEndpointKnowsEveryIDKeyTheResolverReads(t *testing.T) {
	var got []string
	for name := range jsonFields(reflect.TypeFor[idKeys]()) {
		got = append(got, name)
	}
	want := append([]string{rpc.AriaKey}, secondaryIDKeys...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the endpoint checks the spelling of %v, the resolver reads %v", got, want)
	}
}

// Each layer is defended alone: the endpoint hands on a request whose field
// names are the handler's own, and the pin reads a version however it is
// spelled. Either would do for a lone folded field; neither may rely on the
// other.
func TestTheEndpointHandsOnCanonicalFieldNames(t *testing.T) {
	h := &handlers{angelus: &Angelus{}}
	var got json.RawMessage
	next := func(_ context.Context, params json.RawMessage) (any, error) {
		got = params
		return nil, nil
	}
	sent := json.RawMessage(`{"figaro_id":"` + strings.Repeat("a", 32) + `","PATCH":{"object":{"Set":{"mantra":"x"}}},"if_verſion":3,"OUTFITS":["mock"]}`)
	if _, err := h.refusingWholeFormPatches(rpc.MethodSet, next)(context.Background(), sent); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"patch", "if_version", "outfits", rpc.AriaKey} {
		if _, ok := fields[k]; !ok {
			t.Errorf("the endpoint handed on %s without %q", got, k)
		}
	}
	for _, k := range []string{"PATCH", "if_verſion", "OUTFITS"} {
		if _, ok := fields[k]; ok {
			t.Errorf("the endpoint handed on %q as the client spelled it: %s", k, got)
		}
	}
}

func TestThePinReadsAVersionHoweverItIsSpelled(t *testing.T) {
	h := &handlers{angelus: &Angelus{}}
	ctx := authz.WithPrincipal(context.Background(), rpc.Principal{Kind: rpc.PrincipalUser, ID: "guest"})
	for _, tc := range []struct{ method, params string }{
		{rpc.MethodSet, `{"patch":{"object":{"Set":{"mantra":"x"}}},"if_verſion":0}`},
		{rpc.MethodSet, `{"patch":{"object":{"Set":{"mantra":"x"}}},"IF_VERSION":0}`},
		{rpc.MethodQua, `{"form":{"patch":{"object":{"Set":{"mantra":"x"}}},"if_verſion":0}}`},
	} {
		out, pinned, err := h.pinToJudgedVersion(ctx, tc.method, json.RawMessage(tc.params), 7)
		if err != nil || !pinned {
			t.Fatalf("%s %s: pinned %v, %v", tc.method, tc.params, pinned, err)
		}
		var set rpc.SetRequest
		var qua rpc.QuaRequest
		version := uint64(0)
		if tc.method == rpc.MethodSet {
			_ = json.Unmarshal(out, &set)
			version = set.IfVersion
		} else {
			_ = json.Unmarshal(out, &qua)
			version = qua.Form.IfVersion
		}
		if version != 7 {
			t.Errorf("%s %s: the handler reads if_version %d from %s, want the judged 7", tc.method, tc.params, version, out)
		}
	}
}

func membersBody(n int) []byte {
	var b strings.Builder
	b.WriteString(`{"text":"x"`)
	for i := range n {
		b.WriteString(`,"m`)
		b.WriteString(strconv.Itoa(i))
		b.WriteString(`":1`)
	}
	b.WriteString(`}`)
	return []byte(b.String())
}

func fastest(runs int, f func()) time.Duration {
	best := time.Duration(math.MaxInt64)
	for range runs {
		start := time.Now()
		f()
		best = min(best, time.Since(start))
	}
	return best
}

// The twin scan runs before any grant is judged, so a client chooses its
// cost. Four times the members must cost about four times as much.
func TestTheTwinScanCostsInProportionToTheMembers(t *testing.T) {
	quaType := reflect.TypeFor[rpc.QuaRequest]()
	small, large := membersBody(10000), membersBody(40000)
	a := fastest(3, func() { _ = refuseFoldedTwins(small, quaType) })
	b := fastest(3, func() { _ = refuseFoldedTwins(large, quaType) })
	if ratio := float64(b) / float64(a); ratio > 8 {
		t.Fatalf("four times the members took %.1f times as long (%v -> %v)", ratio, a, b)
	}
}

// The dotted-name check reads values the request decode did not need to
// convert; a value it cannot read must refuse the patch, not end the check
// before the member it would have refused.
func TestTheDottedCheckRefusesWhatItCannotRead(t *testing.T) {
	sys := form.Patch{Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Object: &form.ObjectPatch{Set: map[string]form.Value{
		"tags": form.NewValue(json.RawMessage(`{"n":1e999,"a.b":1}`)),
	}}}}}}
	if name, err := dottedUnderHarness(sys, nil); name == "" && err == nil {
		t.Fatal("a dotted member after 1e999 under system passed the check")
	}
	broken := form.Patch{Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Object: &form.ObjectPatch{Set: map[string]form.Value{
		"tags": form.NewValue(json.RawMessage(`{"n":`)),
	}}}}}}
	if _, err := dottedUnderHarness(broken, nil); err == nil {
		t.Fatal("a value the check cannot read passed it")
	}
}

func deepSet(depth int) []byte {
	var b strings.Builder
	b.WriteString(`{"patch":`)
	for range depth {
		b.WriteString(`{"object":{"Update":{"a":`)
	}
	b.WriteString(`{"object":{"Set":{"b":1}}}`)
	for range depth {
		b.WriteString(`}}}`)
	}
	b.WriteString(`}`)
	return []byte(b.String())
}

// A patch nests through Update as deep as the client likes, and the scan
// descends it: four times the depth must cost about four times as much.
func TestTheTwinScanCostsInProportionToTheDepth(t *testing.T) {
	setType := reflect.TypeFor[rpc.SetRequest]()
	small, large := deepSet(1000), deepSet(4000)
	a := allocatedBy(func() { _ = refuseFoldedTwins(small, setType) })
	b := allocatedBy(func() { _ = refuseFoldedTwins(large, setType) })
	if ratio := float64(b) / float64(max(a, 1)); ratio > 8 {
		t.Fatalf("four times the depth allocated %.1f times as much (%d -> %d bytes)", ratio, a, b)
	}
}

func TestARequestTheTwinScanCannotReadIsRefused(t *testing.T) {
	for _, body := range []string{`{"patch":`, `{"text":"x",}`, `{"text":"x"`, `{"a":1} {"b":2}x`} {
		if err := refuseFoldedTwins(json.RawMessage(body), reflect.TypeFor[rpc.QuaRequest]()); err == nil {
			t.Errorf("%s passed the scan", body)
		}
	}
	for _, body := range []string{``, `null`, ` `} {
		if err := refuseFoldedTwins(json.RawMessage(body), reflect.TypeFor[rpc.QuaRequest]()); err != nil {
			t.Errorf("%q, a request with no params, was refused: %v", body, err)
		}
	}
}
