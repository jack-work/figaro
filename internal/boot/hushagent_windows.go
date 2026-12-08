//go:build windows

package boot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

func awaitAgentGone(ctx context.Context, runtimeDir string, within time.Duration) error {
	sock := HushAgentSocket(runtimeDir)
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(sock); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("hush: stopped waiting for the old agent's socket %s to go: %w", sock, ctx.Err())
		}
	}
	return nil
}

func waitOutHushHolder(context.Context, string, time.Duration) (held, settled bool, pid string) {
	return false, true, ""
}

func AwaitHushAgentExit(string, time.Duration) (pid string, held bool) { return "", false }

func retireAgentOutsideRuntimeDir(context.Context, string) error { return nil }

func HushAgentPidText(string) string { return "unknown" }
