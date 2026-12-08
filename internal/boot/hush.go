package boot

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	hush "github.com/jack-work/hush/client"
	"github.com/jack-work/hush/managed"
)

func HushClaimPath() string {
	return filepath.Join(AngelusRuntimeDir(), "hush-agent")
}

func HushUsersDir(sock string) string {
	return filepath.Join(filepath.Dir(sock), "figaro-users")
}

func HushUserKey(runtimeDir string) string {
	sum := sha256.Sum256([]byte(runtimeDir))
	return hex.EncodeToString(sum[:8])
}

func ClaimHushAgent(mode managed.Mode, hushRuntimeDir string) error {
	if mode != managed.ModeEmbedded {
		return nil
	}
	if hushRuntimeDir == "" {
		return errors.New("hush claim: empty runtime dir")
	}
	sock := HushAgentSocket(hushRuntimeDir)
	mine := AngelusRuntimeDir()
	if err := os.MkdirAll(mine, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(HushUsersDir(sock), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(HushUsersDir(sock), HushUserKey(mine)), []byte(mine+"\n"), 0o600); err != nil {
		return err
	}
	return os.WriteFile(HushClaimPath(), []byte(sock+"\n"), 0o600)
}

func HushAgentSocket(runtimeDir string) string {
	return filepath.Join(runtimeDir, "agent.sock")
}

var (
	hushUsersMu sync.Mutex
	hushUsers   []func(*managed.Hush)
	hushUsed    *managed.Hush
)

func OnHush(f func(*managed.Hush)) {
	hushUsersMu.Lock()
	used := hushUsed
	if used == nil {
		hushUsers = append(hushUsers, f)
	}
	hushUsersMu.Unlock()
	if used != nil {
		f(used)
	}
}

func startedHushClient() *hush.Client {
	hushUsersMu.Lock()
	defer hushUsersMu.Unlock()
	if hushUsed == nil {
		return nil
	}
	return hushUsed.Client()
}

func strategyHush() (*managed.Hush, error) {
	h, err := Hush()
	if err != nil {
		return nil, err
	}
	hushUsersMu.Lock()
	if hushUsed != nil {
		hushUsersMu.Unlock()
		return h, nil
	}
	hushUsersMu.Unlock()
	if !daemonHushGate.Await() {
		return nil, fmt.Errorf("hush: %w", ErrHushGateShut)
	}
	if err := EnsureHushReady(h); err != nil {
		return nil, fmt.Errorf("hush: %w", err)
	}
	hushUsersMu.Lock()
	first := hushUsed == nil
	hushUsed = h
	users := hushUsers
	hushUsers = nil
	hushUsersMu.Unlock()
	if first {
		for _, f := range users {
			f(h)
		}
	}
	return h, nil
}

func strategyHushClient() (*hush.Client, error) {
	h, err := strategyHush()
	if err != nil {
		return nil, err
	}
	return h.Client(), nil
}
