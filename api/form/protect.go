package form

import (
	"fmt"
	"sort"
	"strings"
)

// CheckWritable refuses an unprivileged write to a system-managed key.
func CheckWritable(p Patch, privileged bool) error {
	if privileged {
		return nil
	}
	if p.Scalar != nil || p.List != nil {
		return fmt.Errorf("a form is an object: a patch sets or removes its keys, never replaces the whole form")
	}
	var bad []string
	for _, e := range p.Entries() {
		if _, ok := rootOf(WriterRuntime, e.Key); ok {
			bad = append(bad, e.Key)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("%s: written by the harness, not by hand", strings.Join(bad, ", "))
}

func SystemManagedKeys() []string {
	out := RootsOf(WriterRuntime)
	sort.Strings(out)
	return out
}
