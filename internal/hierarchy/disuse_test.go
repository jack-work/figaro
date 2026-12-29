package hierarchy

import "testing"

func TestWhoEndsByDisuseStandsUnderAnyone(t *testing.T) {
	for _, c := range []struct {
		place, stay int64
		fits        bool
	}{
		{0, 0, true}, {0, 9, true}, {5, 0, false}, {5, 9, false}, {9, 5, true},
		{5, EndsByDisuse(9), true}, {EndsByDisuse(5), EndsByDisuse(9), true},
		{EndsByDisuse(5), 9, false}, {EndsByDisuse(5), 0, false}, {EndsByDisuse(9), 5, true},
	} {
		if got := outlasts(c.place, c.stay); got != c.fits {
			t.Errorf("a stay until %d under one until %d: %v, want %v", c.stay, c.place, got, c.fits)
		}
	}
}
