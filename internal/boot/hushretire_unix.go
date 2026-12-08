//go:build !windows

package boot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	hushclient "github.com/jack-work/hush/client"
)

var hushRetireWait = 30 * time.Second

func retireAgentOutsideRuntimeDir(ctx context.Context, runtimeDir string) error {
	raw, err := os.ReadFile(HushClaimPath())
	if err != nil {
		return nil
	}
	sock := strings.TrimSpace(string(raw))
	oldDir := filepath.Dir(sock)
	if sock == "" || oldDir == filepath.Clean(runtimeDir) || !hushAgentAnswers(oldDir) {
		return nil
	}
	if err := hushclient.NewWithSocket(sock).Shutdown(); err != nil && !dialRefused(err) {
		return olderAgentRefusal(sock, runtimeDir, "did not answer the request to shut down")
	}
	if _, held := awaitHushAgentExit(ctx, oldDir, hushRetireWait); held {
		return olderAgentRefusal(sock, runtimeDir, fmt.Sprintf("did not exit within %s of being asked to shut down", hushRetireWait))
	}
	os.Remove(HushClaimPath())
	return nil
}

func olderAgentRefusal(sock, runtimeDir, why string) error {
	oldDir := filepath.Dir(sock)
	pid := "unknown"
	if raw, err := os.ReadFile(filepath.Join(oldDir, "agent.pid")); err == nil {
		pid = digitsOnly(string(raw))
	}
	return fmt.Errorf("an older hush agent (pid %s) still runs at %s, outside this daemon's runtime dir %s, and %s: figaro does not signal it; stop it with `HUSH_RUNTIME_DIR=%s hush down` and try again", pid, sock, runtimeDir, why, oldDir)
}
