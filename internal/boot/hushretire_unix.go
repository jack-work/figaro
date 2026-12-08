//go:build !windows

package boot

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	if sock == "" || oldDir == filepath.Clean(runtimeDir) || !ownedPrivateDir(oldDir) || !hushAgentAnswers(oldDir) || !agentIsRunByUs(sock) {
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
	pid := HushAgentPidText(oldDir)
	return fmt.Errorf("an older hush agent (pid %s) still runs at %s, outside this daemon's runtime dir %s, and %s: figaro does not signal it; stop it with `HUSH_RUNTIME_DIR=%s hush down` and try again", pid, sock, runtimeDir, why, oldDir)
}

func ownedPrivateDir(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == ownUID()
}

func agentIsRunByUs(sock string) bool {
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	uid, err := peerUID(conn)
	if errors.Is(err, errNoPeerCred) {
		return true
	}
	return err == nil && uid == expectedPeerUID()
}

var expectedPeerUID = os.Getuid
