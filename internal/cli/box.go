package cli

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jack-work/figaro/api/sandbox"
	"github.com/jack-work/figaro/internal/activation"
	"github.com/jack-work/figaro/internal/cmdkit"
	"github.com/jack-work/figaro/internal/sandbox/box"
	"github.com/jack-work/figaro/internal/toolcgroup"
)

var boxVerb = verb("box", &cmdkit.Command{
	Long: `A box is a sandbox a daemon reaches over a unix socket: the daemon names
it in [sandbox.boxes.<name>] and an aria picks it with system.sandbox.

  serve   run the local provider behind --socket, rooted at --workspace.
          It holds no figaro state and needs no daemon or config. The
          socket takes the process umask; a stale socket is replaced, a
          live one refused. SIGINT or SIGTERM kills every session it holds.
          --endpoint names the daemon's endpoint for this box as seen inside it:
          every command run here gets FIGARO_TROUPE=unix://<endpoint> and
          FIGARO_RUNTIME_DIR=<its dir>, so figaro in the box calls back
          through the endpoint and never starts a daemon of its own.
          Under a systemd socket unit it serves the socket it was handed, and
          calls wait there while it restarts. --tools-memory-high 22G slows the
          tools, not this server, once they hold that much together
  exec    run one shell command through a served box, stream its output
          and exit with its code (130 cancelled, 124 timed out). stdin
          is not forwarded`,
	Run: func(ctx *cmdkit.RunContext) error {
		sock := ctx.Flag("socket")
		if sock == "" {
			return fmt.Errorf("box: --socket is required")
		}
		switch ctx.Args[0] {
		case "serve":
			if len(ctx.Args) > 1 {
				return fmt.Errorf("box serve takes no arguments")
			}
			return runBoxServe(sock, ctx.Flag("workspace"), ctx.Flag("endpoint"), toolcgroup.Limits{ParentMemoryHigh: ctx.Flag("tools-memory-high")})
		case "exec":
			if len(ctx.Args) < 2 {
				return fmt.Errorf("box exec: name a command after --")
			}
			code, err := runBoxExec(sock, ctx.Flag("cwd"), ctx.Flag("scope"), strings.Join(ctx.Args[1:], " "))
			if err != nil {
				return err
			}
			exitAt(code)
			return nil
		}
		return fmt.Errorf("box: want serve or exec, not %q", ctx.Args[0])
	},
})

func runBoxStandalone(progName string, args []string) int {
	r := cmdkit.NewRouter(progName)
	r.Register(boxVerb)
	return r.Run(args)
}

func runBoxServe(sock, workspace, endpoint string, lim toolcgroup.Limits) error {
	if workspace == "" {
		return fmt.Errorf("box serve: --workspace is required")
	}
	srv, err := box.NewServer(workspace)
	if err != nil {
		return err
	}
	if endpoint != "" {
		if err := srv.CallBackThrough(endpoint); err != nil {
			return err
		}
	}
	if err := lim.Check(); err != nil {
		return fmt.Errorf("box serve: --tools-memory-high: %w", err)
	}
	sockets, err := activation.TakeEnv()
	if err != nil {
		return err
	}
	if toolcgroup.Delegated() {
		tools := toolcgroup.Own(toolcgroup.NewRegistry(), lim)
		if _, err := tools.Root(); err != nil {
			return err
		}
		srv.ScopeCgroups(tools)
		fmt.Fprintln(stderrw, "box: each scope runs in its own cgroup, ended whole when the scope is reaped")
	} else {
		fmt.Fprintln(stderrw, "box: no delegated cgroup (Delegate=yes on this unit): a reaped scope's processes that left its process group (setsid) outlive it")
	}
	ln, err := boxListener(sockets, sock)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(stderrw, "box: serving %s on %s\n", workspace, sock)
	return srv.Serve(ctx, ln)
}

func boxListener(sockets *activation.Sockets, sock string) (net.Listener, error) {
	names := sockets.Names()
	switch len(names) {
	case 0:
		return box.Listen(sock)
	case 1:
		ln, _, err := sockets.Listener(names[0])
		return ln, err
	}
	return nil, fmt.Errorf("box serve: systemd handed it %d sockets (%s), and it serves one", len(names), strings.Join(names, ", "))
}

func runBoxExec(sock, cwd, scope, command string) (int, error) {
	if scope == "" {
		scope = fmt.Sprintf("exec-%d", os.Getpid())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	b, err := box.Provider{Name: sock, Socket: sock}.Open(ctx, sandbox.Spec{Figaro: scope})
	if err != nil {
		return 0, err
	}
	defer b.Close()
	p, err := b.Exec(ctx, sandbox.ExecRequest{Command: command, Cwd: cwd, OnChunk: func(c []byte) { os.Stdout.Write(c) }})
	if err != nil {
		return 0, err
	}
	res := p.Wait()
	switch {
	case res.Canceled:
		return 130, nil
	case res.TimedOut:
		return 124, nil
	}
	return res.ExitCode, nil
}
