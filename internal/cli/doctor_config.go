package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/jack-work/figaro/internal/config"
)

type configProfile struct {
	Name  string `json:"name"`
	SetIn string `json:"set_in,omitempty"`
}

type daemonLayers struct {
	Same   bool   `json:"same"`
	Known  bool   `json:"known"`
	Detail string `json:"detail,omitempty"`
}

type configReport struct {
	Overlay  string             `json:"overlay,omitempty"`
	ReadOnly bool               `json:"read_only"`
	Bases    []string           `json:"bases,omitempty"`
	Profile  *configProfile     `json:"profile,omitempty"`
	Daemon   daemonLayers       `json:"daemon"`
	Keys     []config.KeyOrigin `json:"keys"`
	Shadows  []config.Shadow    `json:"shadows,omitempty"`
	Locks    []config.LayerLock `json:"locks,omitempty"`
}

func judgeDaemonLayers(mode string, cli map[string]string, env func() (map[string]string, bool)) daemonLayers {
	if mode == "house" {
		return daemonLayers{Detail: "the daemon runs as another user (house mode)"}
	}
	daemon, ok := env()
	if !ok {
		return daemonLayers{Detail: "no daemon of yours is running, or its environment is not readable here"}
	}
	if err := configSkew(cli, daemon); err != nil {
		return daemonLayers{Known: true, Detail: err.Error()}
	}
	return daemonLayers{Known: true, Same: true}
}

func buildConfigReport(loaded *config.Loaded, mode string) *configReport {
	if loaded == nil {
		return nil
	}
	r := &configReport{ReadOnly: loaded.ReadOnly, Bases: loaded.Bases, Keys: loaded.KeyOrigins(), Shadows: loaded.Shadows()}
	if !loaded.ReadOnly {
		r.Overlay = loaded.ConfigDir
	}
	if p := loaded.Config.ConfigProfile; p != "" {
		r.Profile = &configProfile{Name: p, SetIn: loaded.Origin("config_profile")}
	}
	r.Locks, _ = loaded.Locks()
	r.Daemon = judgeDaemonLayers(mode, cliConfigEnv(), daemonConfigEnv)
	return r
}

func printConfigReport(w io.Writer, r *configReport) {
	if r == nil {
		return
	}
	if len(r.Bases) == 0 {
		fmt.Fprintf(w, "config  flat: one directory, %s\n", r.Overlay)
	} else {
		overlay := r.Overlay
		if r.ReadOnly {
			overlay = "none (house mode)"
		}
		fmt.Fprintf(w, "config  overlay %s    base %s\n", overlay, strings.Join(r.Bases, ", "))
	}
	if r.Profile != nil {
		fmt.Fprintf(w, "        profile %s (set in %s)\n", r.Profile.Name, r.Profile.SetIn)
	}
	switch {
	case r.Daemon.Same:
		fmt.Fprintln(w, "        daemon  reads the same layers")
	case r.Daemon.Known:
		fmt.Fprintf(w, "        daemon  differs: %s\n", r.Daemon.Detail)
	default:
		fmt.Fprintf(w, "        daemon  unknown: %s\n", r.Daemon.Detail)
	}
	count := map[string]int{}
	start := 0
	for _, k := range r.Keys {
		count[k.Layer]++
		if k.StartOnly {
			start++
		}
	}
	fmt.Fprintf(w, "        keys    %d set: %d base, %d profile, %d overlay; %d are start-only (restart after editing)\n", len(r.Keys), count["base"], count["profile"], count["overlay"], start)
	for _, s := range r.Shadows {
		fmt.Fprintf(w, "        shadow  %s: %s hides %s\n", s.Name, s.Wins, strings.Join(s.Hidden, ", "))
	}
	if len(r.Locks) > 0 {
		names := make([]string, len(r.Locks))
		for i, l := range r.Locks {
			names[i] = l.Name
		}
		fmt.Fprintf(w, "        locked  %s\n", strings.Join(names, ", "))
	}
}
