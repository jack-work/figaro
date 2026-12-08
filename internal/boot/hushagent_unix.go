//go:build !windows

package boot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func awaitAgentGone(ctx context.Context, runtimeDir string, within time.Duration) error {
	pid := filepath.Join(runtimeDir, "agent.pid")
	f, err := openOwnPidFile(pid)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("hush: the pid file %s cannot be shown to be this user's, so the old agent's exit cannot be shown: %w", pid, err)
	}
	defer f.Close()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(within); ; {
		if lockFree(f) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("hush: the old agent still holds %s after %s; it is draining, and the next renewal tries again", pid, within)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("hush: stopped waiting for the old agent to release %s: %w", pid, ctx.Err())
		case <-tick.C:
		}
	}
}
