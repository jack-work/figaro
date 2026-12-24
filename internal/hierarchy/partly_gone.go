package hierarchy

import (
	"fmt"
	"strings"
)

type PartlyGoneError struct {
	Gone   []string
	Spared []string
	Err    error
}

func (e *PartlyGoneError) Error() string {
	gone := strings.Join(e.Gone, ", ")
	if len(e.Spared) == 0 {
		return fmt.Sprintf("deleted: %s; the last steps failed and are finished in the background: %v", gone, e.Err)
	}
	return fmt.Sprintf("%d of %d are deleted: %s; not deleted: %s, ask again: %v",
		len(e.Gone), len(e.Gone)+len(e.Spared), gone, strings.Join(e.Spared, ", "), e.Err)
}

func (e *PartlyGoneError) Unwrap() error { return e.Err }
