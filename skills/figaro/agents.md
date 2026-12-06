# Driving figaro from an agent or a script

What is different when the caller is not a human at a terminal. The verbs
themselves are in [cli.md](cli.md); this file is the behaviour around them.

## You already have an identity

Every bash call a figaro makes carries two variables:

```
FIGARO_ARIA=<the figaro's own id>    identity
FIGARO_NO_BIND=1                  may not mutate the pid binding
```

So a shell-out is statically attended to the figaro that spawned it. These need
no `--id`, because they already mean you:

```sh
figaro state                 your form
figaro set mantra "..."      patch your form
figaro status                your provider, model, context
figaro show -n 5             your last 5 turns
figaro send -f -- <text>     a note to yourself; mid-turn it steers the turn
```

It is an identity, not a binding. Nothing is written to the angelus, nothing is
inherited from the terminal that started the daemon, and it cannot be moved.
`figaro attend` refuses from inside a figaro for exactly that reason. Reaching
anyone else takes an explicit id on every verb:

```sh
figaro send --id <other> -- <prompt>
figaro show --id <other>
figaro kill <other>
```

A dangling id, meaning your figaro was killed while your shell-out was running,
reports "nothing bound" rather than erroring, so a script keeps its normal
branch.

## Binding is off by default for you

The pid binding exists so an interactive shell can `attend` once. Scripts must
not *mutate* it. Writing one (`attend`, and the implicit bind a new figaro does)
is disabled when `FIGARO_NO_BIND=1` is set, when `--no-bind` is passed, or when
neither stdin nor stderr is a TTY.

*Reading* one is not, since 0.21.2: asking which figaro a shell attends survives
a missing TTY, so prompt segments and `figaro status | jq` work. `--no-bind`
still hides it: that is a stated intent, not a guess about the terminal.
`--bind` forces the write path on where the TTY rule would switch it off.

None of this reaches you: `FIGARO_ARIA` outranks every rung above, so an
figaro's shell-out is attended to itself and can neither read nor write the
parent shell's binding. That is the failure being prevented, a child figaro
grabbing its parent's binding and forking the wrong figaro, and it is now
answered by identity rather than by guessing at file descriptors.

## Child figaros

```sh
figaro new -r -S system.ttl=1h -- <p>   a one-off, raw output for a pipe; reaps itself
figaro new -- <prompt>             a child figaro you can keep talking to
figaro send --id <id> -r -- <p>    talk to it again
figaro kill --now <id>             when done: gone at once (a plain kill lingers 3 days)
```

EVERY FIGARO IS PERSISTENT (2026-08-19: ephemeral figaros were cut -- one behaviour
instead of two). `-r` is about formatting only; when you are done with a
child figaro, `figaro kill --now <id>` (a plain `kill` reaps it and purges it
three days later, restorable until then), or give it `-S system.ttl=<d>` at birth and the
daemon removes it. Fan several out in parallel when the sub-questions are
independent. [subagents.md](subagents.md) has the fan-out patterns, and the
**figscript** skill (not bundled: it lives in the repo's `skills/`) has the
full scripting recipe. Neither is repeated here.

## Knowing whether a child figaro is still working

Every figaro publishes a `state`:

| state | meaning |
|---|---|
| `dormant` | not loaded in memory, nothing running |
| `idle` | loaded, no turn in flight and nothing queued |
| `active` | an event is being drained (a turn in flight), **or** work is queued behind one |
| `suspended` | the daemon halted it on the way down (stop, upgrade); a cut-off turn and the queue resume on the next angelus |

The source, in `Agent.Info` (`internal/figaro/agent.go`):

```go
state := "idle"
switch {
case a.suspended.Load() && !a.turnRunning.Load():
	state = StateSuspended
case !a.inbox.Quiet():
	state = "active"
}
```

`dormant` is stamped by the angelus when it merges disk-backed figaros into the
list response.

**`Quiet` is not "nothing pending".** A running turn normally has an empty
inbox, because the event was dequeued to start it; `Quiet` is false while the
drain loop holds that event too. Read it as pending-only and a busy agent
reports `idle`, so a supervisor polling "is my worker still going" collects it
mid-flight. Trust the quoted line over any prose about it, including this
paragraph.

Recipes:

```sh
figaro status <id> -j | jq -r .state                          one figaro
figaro list -j | jq -e 'any(.state == "active")' >/dev/null   busy, by exit code
figaro listen <id>                                            live frames, pushed
```

`figaro list -j` is the global view: every figaro, including anchors. It is the
right tool for a supervisor polling a fleet it spawned, and the wrong tool for
"who is next to me", which is scoped `figaro ls`.

Caveats worth knowing before you build on this:

- `active` is edge-triggered off inbox depth. A turn parked waiting on the
  provider still reads `active`; the flip happens when the drain loop finishes
  the event.
- `last_active` (ms epoch, in `list -j` and `status -j`) is the recency signal
  for dormant and idle figaros. It is the last TURN. A live row also carries
  `agent_since` (when its agent was built) and, if it was restored rather than
  born, `woke_by`, the RPC method that woke it.
- Do not poll a method that needs an agent (`figaro.queued`, `figaro.study`)
  against figaros you are merely watching: each call wakes a sleeper, and the
  sweep will name you for it (see contributing/reclamation.md).
- There is no push notification of state transitions on the CLI surface.

## Do not poll in a loop

Polling in a loop burns turns and holds context. When you are waiting on
something you did not start synchronously, arm a reminder instead and let it
call you back. That is what the **figla** skill is for. Never sleep inside a
tool call, and never spawn an ad-hoc `sleep && ...` shell.

## Backgrounding, and the pipe that decides it

The bash tool runs each command in its own process group and waits up to
`yieldMs`. If the command is still running it is backgrounded as a tracked
session rather than killed, and you follow it with the `process` tool.

Completion is signalled by the output pipe reaching EOF, not by the foreground
exiting. Two consequences:

- A bare `cmd &` child inherits the pipe, so the call stays open until that
  child finishes. Its work is captured but is **not done when the call
  returns**.
- A redirected `cmd >/dev/null 2>&1 &` releases the pipe, so the call returns
  at once and the child orphans: still running, untracked, invisible to the
  `process` tool.

Use `background: true` with the `process` tool, or `cmd & wait`, or serial
commands. Do not background with a bare `&` and assume completion.

## A fenced diff in your output is drawn as a diff

Your tool output lands in someone's transcript. A region you FENCE as a diff is
painted like the `edit` tool's result rather than as plain text: deletions and
additions in the diff colours, `@@` hunks and `---`/`+++` headers in their own,
and the fence lines themselves never shown.

````sh
{ echo '```diff'; git diff -U2; echo '```'; }
````

The info string may be `diff`, `figdiff` or `patch`, and `~~~` fences work too,
which is what to reach for when the command already has to survive two layers
of shell quoting. The same fence in your PROSE gets the same picture.

Nothing else is interpreted. The renderer never guesses a diff from the shape
of a line, so ordinary output that happens to start with `-` is safe, and a
fence you did not write (a file's own contents, echoed back by `write`) is left
alone.
