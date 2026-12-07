package angelus

import (
	"os"
	"testing"

	"github.com/jack-work/figaro/internal/testfence"
)

// Run from a figaro's tool shell, FIGARO_ARIA names that figaro, and an sdk
// client dialled before a test clears it calls the test daemon as a figaro
// it does not hold.
func TestMain(m *testing.M) {
	testfence.Install()
	os.Exit(m.Run())
}
