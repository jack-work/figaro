# Testing standards (NixOS hosts)

Draft, 2026-12-02. Read [maintaining.md](maintaining.md) first; this is the
part of it that changed when figaro moved onto NixOS.

## What changed

On merlin figaro runs as `figaro.service`, a systemd **user** unit
(`~/.config/systemd/user/figaro.service`, from the Home Manager module), as
`gluck`. The unit sets `FIGARO_RUNTIME_DIR=%t/figaro`, and every tool shell a
figaro opens is the daemon's child, so it inherits that variable along with
`FIGARO_ARIA`, `FIGARO_NO_BIND` and `FIGARO_NO_SELF_SPAWN`. Assume the ambient
environment points at the live daemon, always.

That is how a probe in `.#clean` ran six real turns on 12-02: the shell kept
the inherited `FIGARO_RUNTIME_DIR` and printed dev paths while it talked to
the real socket.

## The rules

1. **The live daemon is never a test subject.** Nothing a test, probe,
   benchmark or dev shell runs may resolve a `FIGARO_*` path from the ambient
   environment. A path is set explicitly or the run refuses to start.
2. **Isolated shells overwrite, never inherit.** `.#clean`, `.#snapshot` and
   `.#sandbox` assign their path knobs unconditionally. Composing knobs from
   outside takes `FIGARO_DEV_INHERIT=1` **and** every path knob set on the same
   command line (`scripts/devpane.sh` is the model). A flake check enters each
   isolated shell with the knobs preset to the real paths and fails if any
   survives.
3. **Harnesses start clean.** A script or test that spawns `figaro` builds its
   environment from nothing it did not choose: `env -u` every inherited
   `FIGARO_*`, then set what it needs. Every Go package with a `TestMain` calls
   `testfence.Install`, and `testfence.Install` unsets the inherited
   `FIGARO_*` set, so a test that forgets `t.Setenv` fails closed.
4. **Daemon behaviour is tested in a NixOS VM.** Anything that depends on the
   unit, socket activation, the Home Manager or NixOS module, restart and
   upgrade, uids, cgroups or the sandbox is proven in a `runNixOSTest` under
   `nix/tests/` (`hm-daemon-unit.nix` is the template), with
   `nix/tests/stub_model.py` as the provider. Not on the host.
5. **Real terminals use private tmux servers.** `tmux -S <tempdir>/tmux.sock`
   in tests, `tmux -L <lane>` by hand. Never the user's server, never a bare
   `tmux`. The binary in the pane comes from a dev shell or
   `scripts/devpane.sh`.
6. **No real providers in automated tests.** Fakes or the stub model. A test
   that must spend real tokens is run by Gluck's word, in a devpane with its
   own hush, with the budget stated in the lane brief.
7. **Test code is committed.** Probes, harnesses, benchmark scripts and
   oracles live on the lane branch (`*_test.go`, `scripts/`, `nix/tests/`) and
   are pushed to keel with each commit. `/var/tmp` is scratch for output only;
   it did not survive the move to merlin.
8. **Heavy runs are queued and recorded.** Full test runs, flake checks and
   benchmarks run one at a time (on Gluck's machines, through the
   impresario's `heavy.sh`); anything longer than a
   few minutes runs as `systemd-run --user` with a figla reminder, not in a
   tool call. Benchmarks record load and cpu PSI next to the numbers.

## Tiers

| Tier | Command | Hermetic by | Runs |
|---|---|---|---|
| unit | `go test -short ./...` in the worktree | `t.TempDir`, `t.Setenv`, `testfence` | every change |
| quick | `nix build .#checks.x86_64-linux.quick` | the Nix sandbox | every READY |
| release | `nix build .#checks.x86_64-linux.release` | Nix sandbox plus VMs | before a merge, in the release gate |
| pty | Go tmux tests, `scripts/paint-*.sh`, devpane | private tmux server, dev store | anything that paints |
| manual | an isolated dev shell, named in the READY note | rule 2 | owner validation |

merlin has `/dev/kvm` and the `nixos-test` system feature, so the release tier
and single VM checks (`.#checks.x86_64-linux.hm-daemon-unit-vm`) run there.

## READY evidence

A READY note names the head commit, the check attributes run and their
result, the dev shell used for manual validation, and the test that failed
before the fix (see "Start red" in maintaining.md). "Tests pass" without the
attribute is not evidence.

## From inside a figaro

```sh
env $(env | sed -n 's/^\(FIGARO_[A-Z0-9_]*\)=.*/-u \1/p') \
  nix develop .#clean --command figaro …
```

The shell's own knobs are then the only `FIGARO_*` values in play.
