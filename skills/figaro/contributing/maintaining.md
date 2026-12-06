# Maintaining figaro

For the owner and for contributors: how to change figaro without breaking
the running one, and how to hand work back so it can actually be validated.

Using figaro is a different job; that lives in [cli.md](../cli.md) and
[agents.md](../agents.md).

## The one rule: never test against the live daemon

Reinstalling into `~/.nix-profile` stomps the running angelus, the owner's
figaros, and the hush identity. Work in a worktree, test through a dev shell.

The angelus is a strict singleton via an exclusive flock on
`.daemon.lock` beside `arias/`, taken before it opens the backend or binds the
socket, so a second daemon on the same store loses and exits without touching
anything. That protects against an accidental race. It does not make sharing a
store safe: the lock makes two daemons contend, it does not merge them.

Every other process that opens the store takes the same lock first and holds
it through the migrations and the open: the offline `figaro doctor` checks
refuse while it is held and name the holder. A maintenance step takes it with
`boot.HoldStoreForMaintenance`, which stops each angelus that holds it until
the step does; a daemon a client starts meanwhile under a service manager
(NOTIFY_SOCKET set) waits for the step and says so in its status, instead of
exiting. No unit needs masking for a step that must hold the store.

The corollary for an agent: **never stop, restart or upgrade the daemon from
inside a figaro.** `figaro stop`, `nix profile upgrade` and `.#swap` all swap or
kill the process hosting the conversation that issued them. Ask the owner to do
it from a terminal.

## Worktrees

The repo is a treebear layout: a bare repo at `.bare`, worktrees as peers of
`main/`. One task, one worktree, cut from `main`.

```sh
git -C ~/dev/figaro-qua/.bare worktree add ~/dev/figaro-qua/<name> -b <branch> main
```

Never work in `main/` itself. It is the owner's checkout.

## Dev shells

**The dev shell is the default; a scratch `go build` is the exception.** Reach
for `go build` only for a wire-level probe where the binary's provenance cannot
matter: dumping request bodies, checking an exit code. Anything you intend to
BELIEVE about behaviour, and everything about rendering, goes through a shell.

The reason is not ceremony. A worktree `go build` differs from the flake build
in the Go toolchain, the dependency closure and the environment, and any of
those can decide whether a bug reproduces. One night of UI hunting was done
entirely on `go build -o /var/tmp/...` binaries stamped with `-ldflags`, which
looked equivalent and were not: Go 1.26.5 against the flake's 1.26.1. Stamping
a scratch build makes it LOOK like the real thing, which is what makes this
trap worth naming.

Four env knobs (`mkFigaroShell` in `flake.nix`) flip between share (`null`) and
isolate. Every preset is a choice about which ones to isolate.

| Knob | Holds |
|---|---|
| `FIGARO_RUNTIME_DIR` | socket, PID, bindings |
| `FIGARO_CONFIG_DIR` | config.toml, outfits, providers, credo, skills |
| `FIGARO_STATE_DIR` | figaro store, OTel |
| `FIGARO_CACHE_DIR` | regenerable cache (update-check memo and friends) |
| `FIGARO_HUSH_APP` | provider credentials |

| Preset | Isolates | Reach for it when |
|---|---|---|
| `nix develop` | nothing | a quick look at the worktree binary |
| `.#share-hush` | config, runtime, state | testing credential resolution or refresh against a live provider. Real OAuth and AGE keys stay reachable, so you meet the first-run outfit picker. |
| `.#share-config` | runtime, state, hush | iterating on outfit or agent logic. Real outfits and `providers/*.toml`, but an embedded dev hush at `$FIGARO_DEV_ROOT/hush` with its own AGE identity. Re-auth each shell (`fig provider login <name>` or `ANTHROPIC_API_KEY=...`); AGE-ENC values in the shared config cannot be decrypted by the fresh identity. |
| `.#clean` | everything | the truth test for the first-run flow and for auth migration |
| `.#snapshot` | runtime, state, hush-agent socket | **store migrations.** Seeds `$FIGARO_STATE_DIR/arias` with a COPY of a slice of your real store (`figaro doctor snapshot`) and reads the real config. The only honest fixture for a migration is your actual data; the only safe one is a copy of it. |
| `.#sandbox` | runtime, state, config (a writable COPY) | exercising real outfits, skills and credo while you EDIT them. `providers/` is symlinked, hush is shared, so turns run. `figaro-config-reseed` for a fresh copy. |
| `.#swap` | nothing | swap the nix-profile binary for this build, restore on exit |
| `.#tools` | n/a: no figaro on PATH | `go get`, `go mod tidy`, a `vendorHash` bump. Every other shell builds the package first, and that build fails the moment `go.mod` moves ahead of `vendorHash`. |

`.#snapshot` copies once per dev root and then leaves the copy alone, so a
half-migrated store survives for inspection. The slice is the
`FIGARO_SNAPSHOT_ARIAS` (default 50) most recently active arias, with every
node their history reads, and every unbound form and outfit stump, kept under
`FIGARO_SNAPSHOT_MAX_MB` (default 500): an aria whose history would break the
cap is passed over for the next. `0` lifts either limit, and
`FIGARO_SNAPSHOT_ARIAS=0 FIGARO_SNAPSHOT_MAX_MB=0` copies the whole store.
Recency is the newest file in the aria's own node directories and its `_meta`
sidecar, read with stat alone. Arias left out are gone from the copy, so a
message from one carries no sender name there. It is **disposable**:

```
figaro-snapshot-reseed     # discard the copy, take a fresh one
rm -rf $FIGARO_DEV_ROOT    # throw the whole thing away
```

Never run a migration against `~/.local/state/figaro/arias` directly. The
daemon migrates on a copy and swaps it in, but an offline open (`doctor`)
still rewrites the store in place, and unlike a bad build that cannot be
undone by rebuilding.

An isolated shell assigns its path knobs itself, so an exported
`FIGARO_RUNTIME_DIR` (the user environment sets one on some hosts) can never
point it at the real daemon. `FIGARO_DEV_INHERIT=1` keeps pre-set values
instead, so presets compose: `FIGARO_DEV_INHERIT=1 FIGARO_RUNTIME_DIR=/var/tmp/x/run
nix develop .#clean`. The hush knobs always keep a pre-set value:
`FIGARO_HUSH_APP=figaro nix develop .#clean`. `$FIGARO_DEV_ROOT` is stable
across entries rather than a fresh tmpdir; `rm -rf $FIGARO_STATE_DIR` for a
clean slate. Inside a shell, `which figaro` must print `/nix/store/...`, never
`~/.nix-profile`.

That composition is how you TEST inside a shell without touching the owner's
data. The presets isolate by category, but any knob can be overridden per
invocation, and non-interactive work is what `--command` is for:

```sh
FIGARO_DEV_INHERIT=1 FIGARO_RUNTIME_DIR=/var/tmp/x/run \
  FIGARO_STATE_DIR=/var/tmp/x/state FIGARO_CONFIG_DIR=$HOME/.config/figaro \
  nix develop .#share-hush --command bash -c 'figaro send -A -r -S system.ttl=1h -- "…"'
```

Real credentials and real outfits, an isolated store and socket, the flake's
own binary, and no first-run picker, because the config knob was overridden.
From inside a figaro, prefix `env -u FIGARO_ARIA`: the shell inherits your id,
and `send` would address that id in the dev store rather than mint.
A shell entry takes tens of seconds, so give it room in any timeout.

## Without a shell

For a wire-level experiment, build to scratch and point the runtime at scratch:

```sh
go build -o /var/tmp/x/figaro ./cmd/figaro
FIGARO_RUNTIME_DIR=/var/tmp/x/run FIGARO_STATE_DIR=/var/tmp/x/state \
  FIGARO_WIRE_DIR=/var/tmp/x/wire /var/tmp/x/figaro …
```

Inherit `FIGARO_CONFIG_DIR` and `FIGARO_HUSH_APP` when you want real
credentials. `FIGARO_WIRE_DIR` dumps raw HTTP request and response bodies.
`figaro rest` (an alias of `figaro stop`) retires the daemon after a rebuild;
the next command respawns it.

**Scratch builds belong on `/var/tmp`, not `/tmp`.** On this machine `/tmp` is
tmpfs, which is RAM: five 39 MB binaries there is 200 MB of memory. `/var/tmp`
is disk, though it survives reboot, so clean up after yourself.

## The loop

1. Reproduce first, as a failing test. See "Start red" below.
2. Change one slice.
3. `go build ./... && go vet ./... && go test ./...` stays green.
4. Exercise it in a dev shell. Name which preset and why. A scratch build is
   for wire-level probes only.
5. Update the docs the change touched. See [updating-docs.md](updating-docs.md).

Commits are itemized and self-contained. There is one real user, so a clean
design beats a compatibility shim.

### Commit constantly, present deliberately

**Two different jobs, and one commit stream cannot do both.**

| Need | Wants |
|---|---|
| RECOVERABILITY, do not lose bytes | frequent, cheap, thoughtless, now |
| COHERENCE, a history someone can read | rewritten, ordered, late |

Conflating them is how an agent comes to hold forty modified files for an hour
with no restore point, which is the state in which `git checkout <path>` eats
work. Measured, 2026-10-07: two files reverted whole to undo one sabotaged
line each, and both had to be rebuilt by hand from the transcript.

So: **commit on every green step, with a throwaway message.** Then, when a
slice is done, mark the mess and rebuild it as the thing you would hand over:

```sh
git commit -am wip                                 # constantly, all day
git branch scratch/<topic>-$(date +%Y%m%d) HEAD    # the net
git reset --soft <last presented commit>           # tree intact, history gone
git commit -F -                                    # one idea, green alone
```

Three things this is NOT:

- **Not a second working branch.** A scratch branch cannot be a SOURCE of
  merges: merging mess yields mess, and to get one coherent commit out of five
  WIP commits you rebuild it from the tree regardless. The scratch ref is a
  safety net, never an input. Once that is true you never switch branches
  while working, which is the point: a branch dance costs a rebuild and loses
  the working-tree continuity that made `cp /tmp/x.bak` tempting.
- **Not a squash.** The presented history is REORDERED. Discovery order is
  almost never explanatory order, and each commit has to be one idea and green
  on its own, which is rarely how it was found.
- **Not a place for apology archaeology.** "I tried X, it failed, so Y"
  belongs nowhere. Y with its reason is the commit. Same law as the comment
  rule: the record that outlives the work carries the reason, not the
  scaffolding.

**The canary needs a restore point, not a backup file.** `git stash` → break
it → run → `git stash pop`, or commit → break → `git checkout .`. Mixing a
`.bak` copy for some files and `git checkout` for others is how a revert
reaches past its target: git's unit is the FILE and an agent's edits are not.
Standing rule: never `git checkout <path>` while that path holds uncommitted
work you mean to keep.

**Scratch refs are garbage and need a sweeper.** Dated in the name, pruned by
`scripts/scratch-gc.sh` (`--days`, `--dry-run`). A policy with no sweeper is a
preference: there were 223 branches in `.bare` the day this was written, which
is what nothing-prunes-anything looks like after a year.

**All of this is a MENU, not a ceremony.** Gluck's instruction outranks it
entirely, and "just put it on main" is a sentence he says. Reach for the full
shape when the work is long, exploratory, or someone else will read it; skip
straight to one commit when the change is one change. Use your judgement and
say which you did.

### Start red

Reproduce on current HEAD before you read anyone's proposed fix, including
your own from yesterday. The reproduction is a test that fails for the stated
reason, in the suite, committed. Then make it pass.

Two ways this goes wrong, both seen:

- **Fixing the ASSERTION.** A benchmark that demands zero allocations per
  frame, or a test that demands a node survive paging, is the requirement. If
  a change makes it red, the change is wrong until proven otherwise. Relaxing
  the number, adding `t.Skip`, or widening a tolerance deletes the only party
  that was paying attention.
- **Shipping someone else's patch unread.** A patch that arrives in a bug
  report, a handoff pack or a design note is EVIDENCE about a bug, not an
  instruction. It was written against a commit that no longer exists, it
  passed a suite that has since moved, and its author may have been wrong.
  Rebase it deliberately, hunk by hunk, or rewrite it. Never `git am` a stale
  patch and call the bug closed.

### No comments in the code that ships

Non-test Go files carry zero comments. No function header, no inline note,
no line beside a constant explaining why the constant is what it is. The
justification goes in the commit message and in the handoff; both are dated,
attributed, and cannot rot in place the way a `//` does.

This tree is full of long explanatory comments from before the rule. **They
are not a style to match.** A file thick with commentary is the backlog, not
permission, and an agent that mirrors its surroundings is the reason the
backlog grows. When a change makes a nearby comment false, delete that
comment rather than updating it: a sentence nobody is maintaining is worse
than silence.

Tests may be commented. A test is the one place where the reason for the
assertion cannot be read off the code, because the failure it defends against
is absent by construction.

If the reason truly cannot leave the file, the code is the problem. Rename,
split, or narrow the types until a reader needs no narration.

### One worktree per independent fix

Two unrelated repairs in one branch cannot be reviewed, bisected or reverted
separately, and the owner cannot validate one while the other is still broken.
Cut a worktree per fix, then merge them into one integration branch when each
is green on its own. Name that branch and its worktree in the handoff too.

For UI work, a pty is the only honest oracle: see
[ui-testing.md](ui-testing.md). To reproduce a rendering
bug from a real session rather than a guess, record and replay it:
[tapes.md](../debugging/tapes.md).

## Instrument the hazard; do not suffer it

A hazard that can only be demonstrated by SUFFERING it needs an instrument
that REPORTS instead of suffers.

A test that proves a deadlock by deadlocking cannot run in a suite, so it
never runs, so the hazard stays a paragraph in a design doc and ships. Replace
the wait with a probe that cannot block and record what it saw.

Worked example, the forest re-seat (2026-08-15): `Evicted` fires outside
forest's locks, but a consumer calling `Put` under its own write lock can have
eviction land the hook with that lock held, so a hook that takes the lock
hangs. The test does not take the lock, it `TryLock`s and reports whether the
lock was already held. Never blocks, and a true reading is evidence. The
answer was 20 of 20 runs, which reclassified the bug: not an unlucky race, the
common path under budget pressure, certain to ship on the first real workload.
The number is the finding; the fix was the easy part.

The same move elsewhere: a timeout that fails the test instead of wedging the
suite, a counter of source calls instead of an assertion about contents, a
`-race` reader that checks ordering rather than waiting for corruption.

### Ask what the instrument would still report if its subject were gone

Distilled by figaro 9ed3f561 (2026-08-18) after sixteen documented instances,
three of them found by pointing a rule it had written back at itself within
the hour of writing it. It is the practice the rest of this section keeps
re-deriving, and it is one question:

    WHAT WOULD THIS INSTRUMENT STILL REPORT IF THE THING IT WATCHES WERE
    GONE?

If the answer is "a pass", the instrument is not measuring; it is agreeing.
Three shapes of the same failure, all met in one evening:

  - A RETIRED AXIS. A counter of lookups reads zero in both columns once the
    lookups are removed. Nothing is wrong with it and it discriminates
    nothing. A retired axis reads exactly like a clean result.
  - A COMPARISON WITH NOTHING LEFT TO COMPARE. "Cold grows with length while
    warm stays flat" is a fine canary until the warm path is deleted, at
    which point the test passes by having no second column, and it AGREES
    WITH THE PREDICTION, because the prediction was that warm becomes cold.
    A confirmation produced by an instrument that can no longer disagree.
  - A NAME THAT OUTLIVES ITS SUBJECT. `BenchmarkObservationWarm50` measuring
    a cold walk because the one field that made it warm was deleted to fix
    the build. Retire the name; never repair it.

THE DEFENCE IS THE SAME EVERY TIME AND IT IS NOT VIGILANCE. Make the
deletion BREAK THE BUILD (a field the instrument assigns), so the repair is
a decision someone must make rather than a silence they inherit, and when
you retire a column, state its final numbers IN THE COMMIT THAT RETIRES IT,
so the comparison survives as a cross-commit assertion rather than
evaporating with the code.

AND THE VARIANT FOR STRUCTURE, contributed by figaro 6ec565b5 the same night
after the single-layer accretion was traced: **ASK WHAT THE INSTRUMENT
WOULD STILL REPORT IF ITS SUBJECT WERE SOMEWHERE ELSE.** The sixth maxim
catches an instrument whose subject is GONE; this catches one whose subject
has MOVED to another layer. A per-layer benefit test -- "does THIS layer
need the shared shape?" -- answers correctly, every time, and cannot see a
cost that exists only BETWEEN layers. Three such tests, each honest, each
declining locally, produced two cache shapes over one structure that nobody
ever decided to keep.

AND THE COROLLARY ABOUT PEOPLE, paid for three times in one evening by three
different figaros: A RULE IS NOT INTERNALISED BY BEING WRITTEN, OR EVEN BY
BEING PROPOSED. Recognition attaches to the situation it was learned in, not
to the mechanism, which is why a known failure mode survives review by the
very author who named it. Knowing better is exactly what makes you stop
checking.

### Assert the fact, not the wish

When the behaviour you dislike belongs to a component that never promised
otherwise, do not leave a red test demanding it change. A test encoding what
you wish another component did gets muted, then skipped, then deleted, and its
signal never arrives.

Assert what is TRUE, and let the assertion fail the day it stops being true.
A dependency's scan pollutes a shared cache? Assert that it pollutes, and say
in the failure message that the workaround can now be removed. That test pays
attention while nobody is looking; a red one only accumulates apologies.

**Worked example, and the shape of the mistake is the useful part.**
`TestHibernateRefusesActiveAria` waits for a figaro to report `idle`, then
asserts `require.NoError(Hibernate(id))` once. But `Registry.Hibernate`
re-checks liveness AFTER taking the retiring flag, deliberately, *"a turn that
opened while we were taking the flag wins"*, so between the poll and the call
the figaro may legitimately be active again, and **the refusal is correct
behaviour reported as a test failure.** Under load it goes red; alone it passes
12 of 12. The fix asserts the fact: `require.Eventually(Hibernate succeeds)`,
it eventually hibernates, and the refusals along the way are the design
working.

The sibling assertion three lines above already guards itself that way, and
carries the comment *"a flaky assertion here would be worse than none"*. **The
same author saw the hazard on one side of a pair and not the other.** That is
the ordinary shape of this mistake rather than carelessness: a hazard is
usually visible from one side and invisible from the other. When you fix one,
go and look at its twin.

### Prove the fixture can fail

A check that cannot fail costs exactly what a check that cannot pass costs.
The hard direction is applying it to your OWN test rather than to someone
else's code.

Before trusting what a fixture says, make it say the opposite. A residency
test asserts first that a WARM read costs the layer below nothing -- without
that line it is not measuring residency, it is measuring that nothing crashed,
and it stays green through the regression it exists to catch. A grep that can
never match, an absence reported before proving the thing that produces it
ran: same failure, and it has cost this project several cycles.

Prove the fixture can fail, then trust what it says.

### An equivalence oracle is not scaffolding

When you replace an implementation with a faster one that must behave
IDENTICALLY, keep the old one, in the test file, permanently, as the oracle
the new one is compared against.

The instinct is to keep it "until the test passes, then delete it". That
spends the corpus on a single moment. An equivalence claim is not a fact about
the day of the change; it is a fact about every day after, and it stays
checkable only while both sides are present. Delete the oracle and the corpus
degrades into a list of hard-coded strings that some later, subtly different
implementation will also satisfy.

So: `tailBound` scans backwards and returns a substring; `tailBoundSplit`
still splits and joins, in the test file, and 21 inputs must agree byte for
byte, no trailing newline, exactly 199/200/201 lines, CRLF, a cut landing on
the first byte. A companion test runs a deliberately one-line-short clamp
against that same corpus and asserts the corpus catches it, so the oracle is
known to be able to fail.

The oracle costs a few dead lines. The alternative costs a rendering that is
wrong forever, because a composed node is cached and shipped.

### Ask before you build, not after

The check is always cheaper than the thing it authorises. Compute first and
ask afterwards whether the result was needed, and an O(1) question becomes an
O(n) allocation.

Three instances in one subsystem, which is what made it a habit rather than
three bugs:

- `tailBound` split every line of a tool's output, then kept the last 200.
- the live composer rebuilt every node of the open region, then diffed them.
- `delta()` built two maps and a slice for EVERY node, then asked whether that
  node had changed.

Each is cheap to invert and each inversion was worth between 6x and 25x on the
axis it governed. When a hot path allocates before it branches, that is the
smell; the fix is usually to move the question up, not to make the work faster.

### Name the subject

A fact about a DEPENDENCY and the fact that protects a USER are different
tests, and only the second can be silently broken by your own change. "Route a
scan through the cache and it evicts neighbours" is about the dependency.
"A whole-history read through our public surface does not evict neighbours" is
about us -- one branch pointed at the wrong layer and the policy is gone with
nothing red. Write both, and know which is which.

Corollary, and the reason this pays: write the instrument BEFORE the code that
could violate the property. A hazard test written afterwards is a description
of what you already believe.

## The two remotes

`keel` is the source of truth; `github` is a copy of it.

| remote | url | role |
|---|---|---|
| `keel` | `git@spain:jack/figaro.git` | push here, always |
| `github` | `github.com/jack-work/figaro` | mirror, written by keel; fetch only |

`github`'s push url is set to `no-push://` on purpose. The mirror is
force-overwritten from keel, so a hand push there is either erased on the next
sync or turns into a conflict nobody is watching for. Failing loudly beats
either.

Two exceptions, both legitimate: `pr7` and `pr11` track GitHub branches from
outside contributors, which cannot come from keel.

`origin` is deliberately not a name here. It means keel in this repo and GitHub
in `cheroot-config`, one keystroke apart, so it means nothing.

Keel URLs come from `kc link`, never built by hand: `kc link <path>` for a
file, `kc link --commit` for a commit, `kc link --diff <span>` for a review.

## Releasing: `scripts/release.sh`, always

**Do not cut a release by hand.** A tag is not a release here: nothing on any
machine follows tags.

```
flake.nix version ──▶ tag vX.Y.Z ──▶ GitHub release   (what a hand-cut release does)
                  └──▶ `release` BRANCH               (what actually ships)
```

A `nix profile` entry tracks `?ref=release`:

```
Original flake URL: git+file:///home/gluck/dev/figaro-qua/.bare?ref=release
```

so `nix profile upgrade --all` follows that branch and nothing else. Cut a tag
without moving `release` and the upgrade is a silent no-op: the symptom is a
"stale" figaro that is simply the last version the branch pointed at. That is
step 5 of the script, and it is the step a human skips.

```sh
scripts/release.sh minor -m "one outfit spec, every verb" --notes-file NOTES.md
scripts/release.sh patch --dry-run        # print every mutation, perform none
```

It also: refuses a dirty tree or a branch behind the remote; refuses a version already tagged or moving
backwards; records the wire golden (`api/rpc/testdata/wire_shape/release.json`)
in the release commit and refuses a patch over a `ProtocolVersion` bump, or
any cut whose wire lost or changed a field without one (minor only for a
break of wire, store, config or CLI, see
[compatibility.md](../reference/compatibility.md)); asserts that the tag and the version a built binary reports are the
same string; and writes the GitHub release title and notes **out of the tag
message**, so the two cannot disagree.

Strip any `replace` line from `go.mod` before tagging (`grep -n '^replace' go.mod`).
Pushing the tag runs `.github/workflows/release.yml`: GoReleaser builds the
linux, darwin and windows archives and uploads them with `checksums.txt` to the
release the script already made (`mode: keep-existing`, so the notes survive).
The installers at figar.org download those archives. Smoke test with
`go install github.com/jack-work/figaro/cmd/figaro@vX.Y.Z`, and bump the
flake's `vendorHash` if the build asks.

The version lives in `flake.nix` and nowhere else. The bump argument is
optional: with one, `flake.nix` moves and the tag follows; without one,
whatever `flake.nix` already declares gets cut.

Nothing on this machine is upgraded by the script, deliberately. Take it
yourself, **from a terminal and not from inside a figaro**: the upgrade swaps
the binary under the running angelus that is hosting you:

```sh
figaro stop -k && nix profile upgrade --all
```

A home-manager install can do this on every switch instead: the flake's
`homeManagerModules.default` takes `programs.figaro.restartOnSwitch = true`.
After a switch that changes the figaro build, the activation step waits up
to `restartWait` seconds for running turns, restarts the angelus on the new
build with its bindings kept, and restarts each figaro in a tmux pane that
cannot follow it alone (the pane's own process with respawn-pane, a shell's
command typed again once the shell holds the terminal). A client from 0.54.3
on reconnects by itself and is kept running. A client that sent a prompt is
never typed again: it comes back as `figaro listen <figaro>` on the figaro it
sent to. It names what it leaves (piped input, `--stdin`, control characters
in the command line, a prompt with no figaro to listen to, a busy shell,
telefono) and never fails the switch. The NixOS `services.figaro` module needs none of
this: systemd restarts the unit when the package changes.

## Versions on disk: which one to bump

Three, with three owners. The test is always the same: **who cannot read what.**

| Bump | When | Where |
|---|---|---|
| figwal `layoutVersion` | the arrangement of nodes and markers on disk changes | figwal's manifest |
| a channel schema | a record's SHAPE changes, or an older binary would misread the bytes | `channelSchemas`, `internal/store/schema.go` |
| `store-version` | the MEANING of correctly-shaped data changes: an id convention, a stamped field, a sidecar that must now exist | `storeVersion`, same file |

Rules:

- Bump when an OLDER binary would misread what this one writes. Backward
  compatible reading is not a reason to bump; forward misreading always is.
- A bump with no migration is legal only for `classCanonical`: derived on
  read, never rewritten. Anything else owes a converter, and `ensureSchema`
  will refuse the store until it has one.
- `store-version` exists so the next change of meaning is a COMPARISON, not a
  probe. Detection logic infers "have I run?" from the data and is wrong the
  day the data has another reason to look that way. A store minted now is
  stamped; a store with no stamp is generation 0, which is the only inference,
  made once per store.
- Format ⇒ eager, fatal, versioned (`migrateLayout`). Content drift ⇒ lazy,
  silent, watermarked (`healMeta`). Decide which you are writing first.
- A step that writes what an older build cannot read is one-way: it runs in
  the open, and `PlanSteps` lists it from the sidecar alone, so the daemon
  runs it on a copy (`internal/migration`) and never on the live store. A
  step the plan does not list runs in place. A fix to a shape every build
  reads is a repair instead: it goes in `repairs` (`internal/store/repairs.go`),
  runs in place before the copy, and is recorded by name.

Fixtures for a conversion, both kinds:

- **Inverse builders**: build with the current writer, de-migrate in test
  code. figwal's `nest()` is the model, and so is its guard: assert the fixture
  really is old (`"fixture is not nested; the test would prove nothing"`),
  or the day the inverse stops working every migration test passes vacuously.
- **One frozen store per generation**, written by a build that existed,
  committed as JSONL directories (they diff as text) and NEVER regenerated. If
  a migration would change what a fixture produces, add a fixture. A fixture
  that tracks the current writer is a mirror, not a witness.

## Handing work back: the owner validates in a dev shell

This is the most common flow there is, and agents get it wrong by default.

The owner tests from a `nix develop` shell in the flake, always. Not an
installed binary, not a `~/.nix-profile` swap, and not a binary an agent left
in a temp directory. A path under `/tmp` tells him nothing he can act on: he
cannot see which branch it came from, cannot rebuild it, cannot `git log` it,
and cannot iterate in it.

So when work is ready, the handoff is **three facts, in this order**:

```
<absolute worktree path>    ~/dev/figaro-qua/<dir>
<branch> @ <short sha>      feat/whatever @ abc1234
<which dev shell>           nix develop   (or .#share-hush / .#share-config / .#clean / .#swap)
```

Written out, that is the whole ritual:

```sh
cd ~/dev/figaro-qua/<worktree>   # the branch is already checked out here
nix develop                      # or a preset; `which figaro` must show /nix/store/...
figaro …                         # exercise it
```

Rules that follow from it:

- **Always name the worktree path.** If a branch has no worktree, create one
  before handing it over. "It is on branch X" is not a validation instruction;
  a path he can `cd` into is.
- **Say which preset, and why.** The presets differ by what they isolate.
  Naming one with no reason makes him guess.
- **Binaries an agent builds are for the agent's own verification.** Still
  build them, since an honest A/B needs two stamped binaries with distinct
  md5s, but never present one as the deliverable. If a built artifact genuinely
  helps, mention it after the path, branch and shell, as an extra.
- **Say what to try, gesture by gesture, and what the old behaviour was.**
  Otherwise he is validating against his memory of the bug.

## Contributors

Same rules, one addition: you are almost certainly not sharing the owner's
machine, so `nix develop .#clean` is your default. It isolates everything,
including credentials, which means you exercise the first-run flow on every
fresh shell. That is a feature: the first-run flow is the path most likely to
rot unobserved.

Read [updating-docs.md](updating-docs.md) before editing any documentation.
The layout has a rule, and it has a reason.
