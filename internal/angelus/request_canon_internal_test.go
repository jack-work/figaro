package angelus

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

func TestTheDoorKnowsEveryIDKeyTheResolverReads(t *testing.T) {
	var got []string
	for name := range jsonFields(reflect.TypeFor[idKeys]()) {
		got = append(got, name)
	}
	want := append([]string{rpc.AriaKey}, secondaryIDKeys...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the door checks the spelling of %v, the resolver reads %v", got, want)
	}
}

// Each layer is defended alone: the door hands on a request whose field
// names are the handler's own, and the pin reads a version however it is
// spelled. Either would do for a lone folded field; neither may rely on the
// other.
func TestTheDoorHandsOnCanonicalFieldNames(t *testing.T) {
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
			t.Errorf("the door handed on %s without %q", got, k)
		}
	}
	for _, k := range []string{"PATCH", "if_verſion", "OUTFITS"} {
		if _, ok := fields[k]; ok {
			t.Errorf("the door handed on %q as the client spelled it: %s", k, got)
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
