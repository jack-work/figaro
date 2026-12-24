package hierarchy

import (
	"errors"
	"strings"
	"testing"
)

func TestAPartlyFailedDeleteSaysWhoIsGoneAndWhoIsNot(t *testing.T) {
	cause := errors.New("the disk is full")
	for _, tc := range []struct {
		err  *PartlyGoneError
		says []string
	}{
		{&PartlyGoneError{Gone: []string{"b", "@c"}, Spared: []string{"a"}, Err: cause}, []string{"2 of 3 are deleted: b, @c", "not deleted: a", "ask again", "the disk is full"}},
		{&PartlyGoneError{Gone: []string{"a"}, Err: cause}, []string{"deleted: a", "in the background", "the disk is full"}},
	} {
		for _, want := range tc.says {
			if !strings.Contains(tc.err.Error(), want) {
				t.Errorf("%q does not say %q", tc.err.Error(), want)
			}
		}
		if !errors.Is(tc.err, cause) {
			t.Error("the cause is lost")
		}
	}
}
