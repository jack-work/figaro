package angelus_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func TestACastRefusesARolePatchThatIsNotAnObject(t *testing.T) {
	r := newLineageRig(t, "")
	shapes := map[string]form.Patch{
		"scalar": {Scalar: &form.ScalarPatch{After: form.NewValue(json.RawMessage(`"x"`))}},
		"list":   {List: &form.ListPatch{Create: []form.KeyedValue{{Key: "a", Value: form.NewValue(json.RawMessage(`1`))}}}},
	}
	for name, p := range shapes {
		_, err := r.h[rpc.MethodCast](asOwner(), withAria(t, r.child, rpc.CastRequest{RolePatch: &p}))
		if err == nil || !strings.Contains(err.Error(), "object") {
			t.Errorf("%s role patch: %v, want a refusal naming an object", name, err)
		}
	}
}
