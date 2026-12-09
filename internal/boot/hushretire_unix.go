//go:build !windows

package boot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var hushRetireWait = 30 * time.Second

func retireAgentOutsideRuntimeDir(ctx context.Context, runtimeDir string) error {
	raw, err := os.ReadFile(HushClaimPath())
	if err != nil {
		return nil
	}
	sock := strings.TrimSpace(string(raw))
	oldDir := filepath.Dir(sock)
	if sock == "" || oldDir == filepath.Clean(runtimeDir) {
		return nil
	}
	if !dirIsOurs(oldDir) {
		slog.Warn("an older hush agent's directory is not ours; leaving it alone", "dir", oldDir)
		return nil
	}
	conn, status := dialOldAgent(sock)
	if conn != nil {
		defer conn.Close()
	}
	switch status {
	case "", oldAgentGone:
	case oldAgentForeign:
		slog.Warn("the agent at the old socket is not run by this user; leaving it alone", "socket", sock)
		return nil
	default:
		return olderAgentRefusal(sock, runtimeDir, HushAgentPidText(oldDir), status)
	}
	refusedDial := status == oldAgentGone
	pidPath := filepath.Join(oldDir, "agent.pid")
	if err := refuseAPidPathThatIsNotOurRegularFile(sock, runtimeDir, pidPath); err != nil {
		return err
	}
	pidFile, err := openPidFile(pidPath, false)
	switch {
	case err == nil:
		defer pidFile.Close()
	case errors.Is(err, os.ErrNotExist):
		pidFile = nil
	default:
		return fmt.Errorf("an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that cannot be opened to check whether the agent still holds its lock: figaro does not follow, signal or remove it, sends the agent nothing and starts no second agent; stop the agent and fix or remove that file yourself", sock, runtimeDir, pidPath)
	}
	if conn != nil {
		if refusal := askToShutDown(conn); refusal != "" {
			return olderAgentRefusal(sock, runtimeDir, pidOfVerifiedFile(pidFile), refusal)
		}
	}
	switch pid, state := awaitLockOf(ctx, pidFile, hushRetireWait); state {
	case agentHeld:
		if refusedDial {
			return olderAgentRefusal(sock, runtimeDir, pid, fmt.Sprintf("no longer answers on its socket but is still alive: it holds the lock of %s (pid %s)", pidPath, pid))
		}
		return olderAgentRefusal(sock, runtimeDir, pid, fmt.Sprintf("did not exit within %s of being asked to shut down (pid %s)", hushRetireWait, pid))
	}
	os.Remove(HushClaimPath())
	return nil
}

const (
	oldAgentGone    = "gone"
	oldAgentForeign = "foreign"
)

func dialOldAgent(sock string) (net.Conn, string) {
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		if dialRefused(err) {
			return nil, oldAgentGone
		}
		return nil, "did not answer the request to shut down"
	}
	uid, err := peerUID(conn)
	switch {
	case errors.Is(err, errNoPeerCred):
	case err != nil:
		conn.Close()
		return nil, "could not be told apart from another user's agent"
	case uid != expectedPeerUID():
		conn.Close()
		return nil, oldAgentForeign
	}
	return conn, ""
}

func askToShutDown(conn net.Conn) string {
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]string{"op": "shutdown"}); err != nil {
		return "did not answer the request to shut down"
	}
	var resp struct {
		OK bool `json:"ok"`
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil || !resp.OK {
		return "did not accept the request to shut down"
	}
	return ""
}

func refuseAPidPathThatIsNotOurRegularFile(sock, runtimeDir, pidPath string) error {
	fi, err := os.Lstat(pidPath)
	if err != nil {
		return nil
	}
	kind, owner := pathKind(fi), -1
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		owner = int(st.Uid)
	}
	if kind == "regular file" && owner == ownUID() {
		return nil
	}
	what := fmt.Sprintf("a %s owned by uid %d, not a regular file of this user (uid %d)", kind, owner, ownUID())
	switch {
	case owner == ownUID():
		what = fmt.Sprintf("a %s (owned by uid %d), not a regular file", kind, owner)
	case kind == "regular file":
		what = fmt.Sprintf("a regular file owned by uid %d, not by this user (uid %d)", owner, ownUID())
	}
	return fmt.Errorf("an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that is %s: figaro does not follow, signal or remove it, sends the agent nothing and starts no second agent next to a possibly live one; once the agent has stopped, remove %s yourself", sock, runtimeDir, pidPath, what, pidPath)
}

func pathKind(fi os.FileInfo) string {
	switch m := fi.Mode(); {
	case m&os.ModeSymlink != 0:
		return "symlink"
	case m&os.ModeNamedPipe != 0:
		return "fifo"
	case m&os.ModeSocket != 0:
		return "socket"
	case m.IsDir():
		return "directory"
	case m&os.ModeDevice != 0:
		return "device"
	case m.IsRegular():
		return "regular file"
	}
	return "special file"
}

func olderAgentRefusal(sock, runtimeDir, pid, why string) error {
	oldDir := filepath.Dir(sock)
	return fmt.Errorf("an older hush agent (pid %s) still runs at %s, outside this daemon's runtime dir %s, and %s: figaro does not signal it; stop it with `HUSH_RUNTIME_DIR=%s hush down` and try again", pid, sock, runtimeDir, why, oldDir)
}

func pidOfVerifiedFile(f *os.File) string {
	if f == nil {
		return "unknown"
	}
	return trustedPidText(f)
}

func dirIsOurs(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == ownUID()
}

var expectedPeerUID = os.Getuid
