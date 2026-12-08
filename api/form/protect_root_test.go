package form

import (
	"encoding/json"
	"testing"
)

func TestARootScalarOrListPatchIsNotWritable(t *testing.T) {
	scalar := Patch{Scalar: &ScalarPatch{Before: NewValue(json.RawMessage(`{}`)), After: NewValue(json.RawMessage(`7`))}}
	list := Patch{List: &ListPatch{}}
	for name, p := range map[string]Patch{"scalar": scalar, "list": list} {
		if err := CheckWritable(p, false); err == nil {
			t.Errorf("a root %s patch passed the guard", name)
		}
		if err := CheckWritable(p, true); err != nil {
			t.Errorf("a privileged root %s patch was refused: %v", name, err)
		}
	}
}
