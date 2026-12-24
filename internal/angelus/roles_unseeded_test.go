package angelus_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

// unseededRoles is a store just opened: its index of roles is still being
// filled, and the forms can be asked unless scan is set.
type unseededRoles struct {
	*store.XwalBackend
	scan error
}

func (unseededRoles) RoleForms() (map[string]string, bool) { return nil, false }

func (u unseededRoles) ScanRoleForms() (map[string]string, error) {
	if u.scan != nil {
		return nil, u.scan
	}
	return u.XwalBackend.ScanRoleForms()
}

// A successor takes every role of the one before it, so each is looked at
// first. In the moments after a start that must not find none.
func TestTheRolesOfAPredecessorAreKnownBeforeTheirIndexIs(t *testing.T) {
	r := newLicenseRig(t, defaultPolicy)
	keyGrants(r, true)
	named, other := r.role(t, r.x), r.role(t, r.x)
	r.scope(t, r.x, "read:*", "send:*", "fork:*", "set:*", "delete:*", "create:*", "kill:*", "adopt:*", "use:*", "cast:*", "succeed:"+named)
	calls := map[string]func() error{
		"fork": func() error {
			_, err := r.h[rpc.MethodFork](localOwner(), claimed(t, r.x, mustJSON(t, rpc.ForkRequest{FigaroID: r.x, Seat: named, Abdicates: true, RetireTTL: 10 * time.Minute})))
			return err
		},
		"seat": func() error {
			_, err := r.h[rpc.MethodSeat](localOwner(), claimed(t, r.x, withAria(t, r.x, rpc.SeatRequest{FigaroID: r.x, Successor: r.root})))
			return err
		},
	}
	unread := errors.New("a form nobody can read")
	for name, call := range calls {
		r.a.Backend = unseededRoles{XwalBackend: r.backend}
		require.ErrorContains(t, call(), other, name)
		r.a.Backend = unseededRoles{XwalBackend: r.backend, scan: unread}
		require.ErrorContains(t, call(), unread.Error(), name)
		r.a.Backend = r.backend
	}
}
