package angelus_test

import "testing"

// The hub dresses a qua again after the guard. The pre-guard dress must not
// leave a stale sibling (FORM beside form) whose outfits the second dress
// then folds in unjudged.
func TestAGuestCannotSlipAnOutfitPastTheGuardInAStaleSibling(t *testing.T) {
	for name, body := range map[string]string{
		"FORM before form": `"FORM":{"outfits":["seatfull"]},"form":{"outfits":["mock"],"patch":{"object":{"set":{"mantra":"x"}}}}`,
		"Form before form": `"Form":{"outfits":["seatfull"]},"form":{"outfits":["mock"]}`,
	} {
		q := newQuaTraceRig(t)
		if err := q.qua(as("user", "guest"), body); err == nil {
			q.turnTrace(t)
		}
		s, _ := q.r.backend.FormState(q.aria)
		if v, ok := s.Get("system.scopes"); ok {
			t.Errorf("%s: a guest's qua set system.scopes to %s", name, v)
		}
	}
}
