package auth

import (
	"log"
	"os"
	"runtime"
	"testing"

	"github.com/jack-work/figaro/internal/testfence"
	"github.com/jack-work/figaro/internal/testreap"
	"github.com/jack-work/hush/managed"
	"github.com/stretchr/testify/assert"
)

func TestMain(m *testing.M) {
	if managed.IsAgentChild() {
		if err := managed.RunAgentChild(); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}
	reap := testreap.Start()
	testfence.Install()
	os.Exit(reap.Check(m.Run()))
}

// A login under test must never open the user's real browser: go test ./...
// ran the device-flow tests through xdg-open, and a sign-in page landed on
// Gluck's desktop.
func TestATestNeverReachesTheRealBrowser(t *testing.T) {
	cmds := browserCommands(os.Getenv("BROWSER"), runtime.GOOS, "https://x/device")
	assert.Equal(t, []string{testfence.NoBrowser, "https://x/device"}, cmds[0])
}
