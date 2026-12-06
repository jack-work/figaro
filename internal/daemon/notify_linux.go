package daemon

import (
	"log/slog"
	"os"

	"github.com/jack-work/figaro/internal/sandbox/valet"
)

func lockWaitStatus() func(string) {
	if os.Getenv("NOTIFY_SOCKET") == "" {
		return nil
	}
	return func(s string) {
		if _, err := valet.Notify("STATUS=" + s); err != nil {
			slog.Warn("service manager status", "err", err)
		}
	}
}
