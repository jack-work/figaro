package migration

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jack-work/figaro/internal/store"
)

var ErrNotSettled = errors.New("the store needs the daemon's start before an offline tool may open it")

func Unfinished(root string) error {
	state := filepath.Dir(root)
	for _, p := range []string{filepath.Join(state, recordName), filepath.Join(root, idName)} {
		ok, err := exists(p)
		if err != nil {
			return err
		}
		if ok {
			return fmt.Errorf("%w: %s records a migration that has not finished; start the angelus to finish or undo it", ErrNotSettled, p)
		}
	}
	return nil
}

func Settled(root string) error {
	if err := Unfinished(root); err != nil {
		return err
	}
	plan, err := store.PlanSteps(root)
	if err != nil {
		return err
	}
	if plan.Pending() {
		return fmt.Errorf("%w: %s needs %s, which this build runs on a copy at the angelus's start; start it once (figaro ls), then run this again",
			ErrNotSettled, root, strings.Join(plan.Steps, ", "))
	}
	return nil
}
