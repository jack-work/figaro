package boot

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/jack-work/hush/managed"
)

var hushAgentMu sync.RWMutex

func ReviveHushAgent(ctx context.Context, h *managed.Hush) error {
	return ensureHushReadyWith(ctx, h, lockedEnsure(h.EnsureReady))
}

func EnsureHushReady(h *managed.Hush) error {
	return EnsureHushReadyCtx(context.Background(), h)
}

func EnsureHushReadyCtx(ctx context.Context, h *managed.Hush) error {
	return ensureHushReadyWith(ctx, h, h.EnsureReady)
}

func EnsureHushGrant(h *managed.Hush, grant string) error {
	return ensureHushReadyWith(context.Background(), h, func() error { return h.EnsureGrant(grant) })
}

func ensureHushReadyWith(ctx context.Context, h *managed.Hush, ensure func() error) error {
	cfg := h.Config()
	embedded := cfg != nil && h.Mode() == managed.ModeEmbedded
	runtimeDir := ""
	if embedded {
		runtimeDir = cfg.RuntimeDir
	}
	return ensureStarted(ctx, ensure, embedded, runtimeDir)
}

func ensureStarted(ctx context.Context, ensure func() error, embedded bool, runtimeDir string) error {
	if !embedded {
		return ensure()
	}
	if err := retireAgentOutsideRuntimeDir(ctx, runtimeDir); err != nil {
		return err
	}
	return ensureReadyAfterTheHolderLetsGo(ctx, ensure, runtimeDir, hushStartWait)
}

func lockedEnsure(ensure func() error) func() error {
	return func() error {
		hushAgentMu.Lock()
		defer hushAgentMu.Unlock()
		return ensure()
	}
}

var hushStartWait = hushAgentDrainCeiling + 10*time.Second

func ensureReadyAfterTheHolderLetsGo(ctx context.Context, ensure func() error, runtimeDir string, within time.Duration) error {
	err := ensure()
	if err == nil {
		return nil
	}
	held, settled, pid := waitOutHushHolder(ctx, runtimeDir, within)
	switch {
	case !held:
		return err
	case !settled && ctx.Err() != nil:
		return fmt.Errorf("%w; waiting for the agent (pid %s) that holds %s was cancelled: %v", err, pid, filepath.Join(runtimeDir, "agent.pid"), ctx.Err())
	case !settled:
		return fmt.Errorf("%w; the agent (pid %s) holds %s and does not answer, and did not let go in %s: figaro does not signal it, stop it yourself", err, pid, filepath.Join(runtimeDir, "agent.pid"), within)
	}
	return ensure()
}

func RenewHushAgent(ctx context.Context, h *managed.Hush, margin time.Duration) (renewed bool, err error) {
	startNeeded, renewed, err := stopAgentDueForRenewal(ctx, h, margin)
	if err != nil || !startNeeded {
		return false, err
	}
	return renewed, ensureHushReadyWith(ctx, h, lockedEnsure(h.EnsureReady))
}

func stopAgentDueForRenewal(ctx context.Context, h *managed.Hush, margin time.Duration) (startNeeded, renewed bool, err error) {
	hushAgentMu.Lock()
	defer hushAgentMu.Unlock()
	left, err := h.Client().Status()
	if err != nil {
		return true, false, nil
	}
	if h.Mode() != managed.ModeEmbedded {
		return false, false, nil
	}
	remaining, err := time.ParseDuration(left)
	if err != nil || remaining > margin {
		return false, false, nil
	}
	if err := h.Client().Shutdown(); err != nil && !dialRefused(err) {
		return false, false, err
	}
	if err := awaitAgentGone(ctx, h.Config().RuntimeDir, hushAgentDrainCeiling); err != nil {
		return false, false, err
	}
	return true, true, nil
}

const hushAgentDrainCeiling = 2 * time.Minute

func dialRefused(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

func hushAgentGone(err error) bool {
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" || !dialRefused(err) {
		return false
	}
	addr, ok := op.Addr.(*net.UnixAddr)
	if !ok {
		return false
	}
	h := usedHush()
	return h != nil && h.Config() != nil && addr.Name == HushAgentSocket(h.Config().RuntimeDir)
}

func usedHush() *managed.Hush {
	hushUsersMu.Lock()
	defer hushUsersMu.Unlock()
	return hushUsed
}

func reviveUsedHush() error {
	h := usedHush()
	if h == nil {
		return errors.New("hush: no agent in use")
	}
	return ReviveHushAgent(context.Background(), h)
}
