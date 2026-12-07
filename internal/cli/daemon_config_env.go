package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jack-work/figaro/internal/config"
)

const daemonCwdKey = "cwd"

var daemonConfigEnv = readDaemonConfigEnv

func refuseConfigSkew(cli map[string]string) error {
	daemon, ok := daemonConfigEnv()
	if !ok {
		return nil
	}
	return configSkew(cli, daemon)
}

func configSkew(cli, daemon map[string]string) error {
	cwd, _ := os.Getwd()
	daemonCwd := daemon[daemonCwdKey]
	if daemonCwd == "" {
		daemonCwd = cwd
	}
	if !slices.Equal(splitBases(cli[config.BaseEnv], cwd), splitBases(daemon[config.BaseEnv], daemonCwd)) {
		return fmt.Errorf("the daemon reads %s=%q and this shell has %q, so a refusal the daemon's bases would make is not seen here; run it where the daemon's environment is set, or restart the daemon", config.BaseEnv, daemon[config.BaseEnv], cli[config.BaseEnv])
	}
	if d := daemon["FIGARO_CONFIG_DIR"]; d != "" && filepath.Clean(d) != filepath.Clean(cli["FIGARO_CONFIG_DIR"]) {
		return fmt.Errorf("the daemon reads FIGARO_CONFIG_DIR=%q and this shell would write %q, which the daemon never reads", d, cli["FIGARO_CONFIG_DIR"])
	}
	return nil
}

func splitBases(v, cwd string) []string {
	var out []string
	for _, d := range filepath.SplitList(v) {
		if d == "" {
			continue
		}
		if !filepath.IsAbs(d) {
			d = filepath.Join(cwd, d)
		}
		out = append(out, filepath.Clean(d))
	}
	return out
}

func cliConfigEnv() map[string]string {
	return map[string]string{
		config.BaseEnv:      os.Getenv(config.BaseEnv),
		"FIGARO_CONFIG_DIR": config.DefaultConfigDir(),
	}
}

func pickConfigEnv(environ []byte) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(string(environ), "\x00") {
		k, v, ok := strings.Cut(kv, "=")
		if ok && (k == config.BaseEnv || k == "FIGARO_CONFIG_DIR") {
			out[k] = v
		}
	}
	return out
}
