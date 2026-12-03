package cli

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/cmdkit"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/sandbox/valet"
)

var valetVerb = verb("valet", &cmdkit.Command{
	Long: `The valet runs a figaro's tools as you, inside a fence that shows them
only the paths the figaro was granted. Grants live on forms, not here: the
owner writes system.grants.paths on a figaro's form or on a role form, and
the daemon sends the figaro's own grants and those of the roles it holds in
box.open. To the daemon the valet is a box: [sandbox.boxes.<name>] exec
names its socket, and an outfit picks it with system.sandbox.

  serve    answer one call, from figaro-valet.socket (Accept=yes): admit
           the caller only if its uid is a --peer (default: yours), read
           the figaro and its grants from box.open, refuse a grant that has
           expired, runs past --max-grant (default 7d), names another host,
           or holds your home, and serve that box from inside a fence: a
           user, mount and pid namespace whose root holds the system trees
           read-only, an empty home, the granted paths, a scratch directory
           under the valet's state, and --door. The session ends when its
           earliest grant runs out. Your runtime directory, the nix daemon
           socket, the valet's state and every --hide path are absent.
           Refuses when unprivileged user namespaces are off`,
	Run: func(ctx *cmdkit.RunContext) error {
		state := ctx.Flag("state")
		if state == "" {
			state = valet.StateDir()
		}
		switch ctx.Args[0] {
		case "serve":
			v, err := valetFromFlags(state, ctx.Flag("peer"), ctx.Flag("max-grant"), ctx.Flag("door"), ctx.Flag("hide"))
			if err != nil {
				return err
			}
			return runValetServe(v)
		case "fence":
			return runValetFence()
		case "fenced":
			return runValetFenced()
		}
		return fmt.Errorf("valet: want serve, not %q", ctx.Args[0])
	},
})

func runValetStandalone(progName string, args []string) int {
	r := cmdkit.NewRouter(progName)
	r.Register(valetVerb)
	return r.Run(args)
}

func durationOr(raw string, def time.Duration) (time.Duration, error) {
	if raw == "" {
		return def, nil
	}
	return valet.ParseDuration(raw)
}

func valetFromFlags(state, peers, maxRaw, door, hides string) (valet.Valet, error) {
	max, err := durationOr(maxRaw, valet.DefaultMaxGrant)
	if err != nil {
		return valet.Valet{}, err
	}
	v := valet.Valet{State: state, MaxGrant: max, Door: door, Log: stderrw}
	if v.Self, err = os.Executable(); err != nil {
		return v, err
	}
	if v.Home, err = os.UserHomeDir(); err != nil {
		return v, err
	}
	if v.Home, err = valet.CanonicalOrClean(v.Home); err != nil {
		return v, err
	}
	if v.State, err = valet.CanonicalOrClean(state); err != nil {
		return v, err
	}
	v.Peers = []int{os.Getuid()}
	if peers != "" {
		v.Peers = nil
		for _, p := range strings.Split(peers, ",") {
			uid, err := lookupUID(p)
			if err != nil {
				return v, err
			}
			v.Peers = append(v.Peers, uid)
		}
	}
	hide := valetBuiltinHides(v.Home)
	if hides != "" {
		hide = append(hide, strings.Split(hides, ",")...)
	}
	v.Hide, err = canonicalPaths(hide)
	return v, err
}

func valetBuiltinHides(home string) []string {
	return []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".gnupg"),
		boot.StateDir(),
		boot.CacheDir(),
		config.DefaultConfigDir(),
	}
}

func canonicalPaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		c, err := valet.CanonicalOrClean(p)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func lookupUID(name string) (int, error) {
	if uid, err := strconv.Atoi(name); err == nil {
		return uid, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, fmt.Errorf("valet: --peer %s: %w", name, err)
	}
	return strconv.Atoi(u.Uid)
}
