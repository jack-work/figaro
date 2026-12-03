package valet

import (
	"fmt"
	"os"
	"time"

	"github.com/jack-work/figaro/api/sandbox"
)

type Admitted struct {
	Grants  []Grant
	Until   time.Time
	Refused []string
}

func (v Valet) Admit(scope string, asked []sandbox.Grant, now time.Time) Admitted {
	var a Admitted
	for _, g := range asked {
		kept, err := v.admit(g, now)
		if err != nil {
			a.Refused = append(a.Refused, err.Error())
			continue
		}
		kept.Figaro = scope
		a.Grants = append(a.Grants, kept)
		if a.Until.IsZero() || kept.Expires.Before(a.Until) {
			a.Until = kept.Expires
		}
	}
	return a
}

func (v Valet) admit(g sandbox.Grant, now time.Time) (Grant, error) {
	if g.Node != "" && g.Node != v.host() {
		return Grant{}, fmt.Errorf("%s: granted on %s, not on %s", g.Path, g.Node, v.host())
	}
	if !now.Before(g.Until) {
		return Grant{}, fmt.Errorf("%s: expired at %s", g.Path, g.Until.Format(time.RFC3339))
	}
	if max := v.maxGrant(); g.Until.After(now.Add(max)) {
		return Grant{}, fmt.Errorf("%s: runs to %s, past the longest grant this valet allows (%s)", g.Path, g.Until.Format(time.RFC3339), max)
	}
	path, err := Canonical(g.Path)
	if err != nil {
		return Grant{}, fmt.Errorf("%s: %w", g.Path, err)
	}
	if path == "/" || within(v.Home, path) {
		return Grant{}, fmt.Errorf("%s holds the home directory", path)
	}
	mode := "ro"
	if g.Write {
		mode = "rw"
	}
	return Grant{Path: path, Mode: mode, Expires: g.Until}, nil
}

func (v Valet) maxGrant() time.Duration {
	if v.MaxGrant > 0 {
		return v.MaxGrant
	}
	return DefaultMaxGrant
}

func (v Valet) host() string {
	if v.Host != "" {
		return v.Host
	}
	h, _ := os.Hostname()
	return h
}
