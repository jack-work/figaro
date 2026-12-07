package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/config"
)

func refuseConfigWrite(loaded *config.Loaded, what string) error {
	if strings.HasPrefix(what, "provider ") || what == "azure login" {
		if err := loaded.RefuseLocked("table:providers"); err != nil {
			return err
		}
	}
	if loaded != nil && loaded.ReadOnly {
		return fmt.Errorf("%s: this figaro reads its config from %s alone (%s is set and FIGARO_CONFIG_DIR is not); change it in the Nix source", what, strings.Join(loaded.Bases, ", "), config.BaseEnv)
	}
	r := judgeMode(boot.AngelusSocketPath(), os.Getuid(), os.Getenv("FIGARO_NO_SELF_SPAWN") != "1")
	switch r.Mode {
	case "house":
		return fmt.Errorf("%s: house mode, %s, and it never reads your config dir; change it in the Nix source", what, r.Detail)
	case "unknown":
		return fmt.Errorf("%s: whose daemon this is cannot be told (%s), so figaro will not write config it may never read; start your daemon first", what, r.Detail)
	}
	if err := refuseConfigSkew(cliConfigEnv()); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}
