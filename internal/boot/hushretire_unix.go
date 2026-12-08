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
	if err := refuseAPidPathThatIsNotOurRegularFile(sock, runtimeDir, filepath.Join(oldDir, "agent.pid")); err != nil {
		return err
	}
	refusal := shutDownOldAgent(sock)
	refusedDial := refusal == oldAgentGone
	switch refusal {
	case "", oldAgentGone:
	case oldAgentForeign:
		slog.Warn("the agent at the old socket is not run by this user; leaving it alone", "socket", sock)
		return nil
	default:
		return olderAgentRefusal(sock, runtimeDir, refusal)
	}
	switch pid, state := awaitHushAgentExit(ctx, oldDir, hushRetireWait); state {
	case agentHeld:
		if refusedDial {
			return olderAgentRefusal(sock, runtimeDir, fmt.Sprintf("no longer answers on its socket but is still alive: it holds the lock of %s (pid %s)", filepath.Join(oldDir, "agent.pid"), pid))
		}
		return olderAgentRefusal(sock, runtimeDir, fmt.Sprintf("did not exit within %s of being asked to shut down (pid %s)", hushRetireWait, pid))
	case agentUnverifiable:
		return fmt.Errorf("an older hush agent at %s, outside this daemon's runtime dir %s, has a pid path (%s) that cannot be opened to check whether the agent still holds its lock: figaro does not follow, signal or remove it and starts no second agent; stop the agent and fix or remove that file yourself", sock, runtimeDir, filepath.Join(oldDir, "agent.pid"))
	}
	os.Remove(HushClaimPath())
	return nil
}

const (
	oldAgentGone    = "gone"
	oldAgentForeign = "foreign"
)

func shutDownOldAgent(sock string) string {
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		if dialRefused(err) {
			return oldAgentGone
		}
		return "did not answer the request to shut down"
	}
	defer conn.Close()
	uid, err := peerUID(conn)
	switch {
	case errors.Is(err, errNoPeerCred):
	case err != nil:
		return "could not be told apart from another user's agent"
	case uid != expectedPeerUID():
		return oldAgentForeign
	}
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

func olderAgentRefusal(sock, runtimeDir, why string) error {
	oldDir := filepath.Dir(sock)
	pid := HushAgentPidText(oldDir)
	return fmt.Errorf("an older hush agent (pid %s) still runs at %s, outside this daemon's runtime dir %s, and %s: figaro does not signal it; stop it with `HUSH_RUNTIME_DIR=%s hush down` and try again", pid, sock, runtimeDir, why, oldDir)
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
