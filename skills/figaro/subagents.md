# Subagents: parallel figaro sessions

Spawn several `figaro` processes in parallel, each with its own agent, prompt
and tool access. Monitor progress by log growth, collect results when they
finish, revisit any of those agents later.

## The one thing that is not guessable

**`new` mints; `send` speaks to someone who already exists.** An agent's own
shell-outs carry `FIGARO_ARIA=<your id>`, so a bare `figaro send -f -- "..."`
is addressed to *yourself*: the prompt you meant to dispatch arrives back in
your own next turn, and no worker was ever born. Use `new` to spawn, and
`send --id <id>` to steer.

```sh
figaro new -f -j -- "<prompt>"     spawn a worker, print {"aria_id":...}, return now
figaro send -f --id <id> -- "<p>"  steer that worker later
```

**From inside a figaro, `new` needs `mint:*` written in your scopes**, and
what you mint is drawn under you and spends your fan-out budget. Without it
the daemon refuses: `mint: <you> may not create a top-level figaro; fork
yourself instead (figaro fork <you>:1 ...)`. Fork (`figaro fork -f -- go`, or `figaro fork <id>:1 -f -- "<prompt>"`
for a near-empty branch) and steer the fork with `send`. The owner at a terminal
is unaffected. See [reference/fanout.md](reference/fanout.md).

## Spawn or fork

`new` starts a figaro with no history, so its prompt is the whole brief. If
the work belongs to a conversation you are already in, **fork it instead**:
the branch inherits everything you know, and its prompt is a nudge, not a
brief.

```sh
figaro fork --stay -f -- go                    a branch that picks up where you are
figaro fork --stay -f -- "take the second option"
```

Do not restate the task, the plan or the files to a fork; it can read them.
How a branch learns it was forked, and the fork coordinates, are in
[reference/trunks.md](reference/trunks.md).

## Core commands

| Mode | Command | Use case |
|------|---------|----------|
| Spawn, fire and forget | `figaro new -f -j -- "<prompt>"` | Launch a worker and get its figaro id back immediately |
| Spawn, stream to a log | `figaro new -r -- "<prompt>"` | Background work you want to read as it lands |
| One-off | `figaro new -r -S system.ttl=1h -- "<prompt>"` | A throwaway answer; the figaro reaps itself |
| Steer | `figaro send -f --id <id> -- "<p>"` | Give a running worker new instructions |
| Reattach | `figaro listen <id>` | Watch a running figaro's stream |
| Check status | `figaro status <id> -j` | `dormant`, `idle`, `active` or `suspended` |

`-r` (raw) disables ANSI/TUI formatting, giving clean plaintext suitable for
piping and log capture. `-j` emits one line of JSON on stdout for scripting.
`-f` returns your shell immediately and leaves the daemon working.

## Pattern

1. **Launch subagents** backgrounded with `&`, capturing output to log files.
2. **Monitor** via process count, log file sizes, or `figaro status <id>`.
3. **Collect results** by reading log files after processes exit.
4. **Resume** any persistent figaro with `figaro listen <id>` or send follow-ups with `figaro send --id <id> -- "<prompt>"`.

## Example: parallel research

```bash
LOG_DIR="/tmp/figaro-subagents"
mkdir -p "$LOG_DIR"

# Task 1
figaro new -r -- "Research the history of Unix signals. Provide a timeline." \
  > "$LOG_DIR/signals.log" 2>&1 &
PID1=$!

# Task 2
figaro new -r -- "Research the history of Windows IPC mechanisms. Provide a timeline." \
  > "$LOG_DIR/ipc.log" 2>&1 &
PID2=$!

echo "Launched PIDs: $PID1, $PID2"
wait
echo "All done. Results in $LOG_DIR/"
```

## Example: fire and forget with id tracking

```bash
# Launch and capture the figaro id for later
ARIA=$(figaro new -f -j -- "Refactor internal/tool to use interfaces" | jq -r .aria_id)
echo "Launched figaro: $ARIA"

# Check on it later
figaro status "$ARIA"

# Reattach when ready
figaro listen "$ARIA"
```

## Example: one-off fan-out (they reap themselves)

```bash
# Quick parallel lookups, results only
for topic in "goroutines" "channels" "select"; do
  figaro new -r -S system.ttl=1h -- "Explain Go $topic in 3 sentences" > "/tmp/$topic.txt" 2>&1 &
done
wait
cat /tmp/goroutines.txt /tmp/channels.txt /tmp/select.txt
```

## Monitoring

```bash
# Count running figaro subagents
ps -ef | grep -E "figaro (new|send)" | grep -v grep | wc -l

# Check log file sizes (growing = still working, stable = done)
wc -c "$LOG_DIR"/*.log

# Watch growth
watch -n5 'wc -c /tmp/figaro-subagents/*.log'

# List all figaros (global view)
figaro list -g
```

## Notes

- Each subagent gets its own context window and token budget.
- Every figaro remains in the store until removed. Clean up with `figaro kill --now <id>` (a plain `kill` reaps it for three days first, so a fan-out of throwaways lingers in `figaro reaped`), or state a lifetime at birth (`-S system.ttl=1h`) and the daemon removes it once spent; `figaro doctor ttl` lists what is due.
- The angelus daemon manages all concurrent figaros. It starts automatically on the first command that needs it.
- Practical concurrency: depends on your provider's rate limits. 4-8 simultaneous figaros is typical before throttling.
- Subagents inherit the default outfit (provider, model, skills). Pick another at birth with `-O <outfit>`. After birth the route is owner-held: the owner can `figaro set --id <id> system.model <model>` or `figaro reroute --id <id> -O <outfit>`; a figaro cannot.
- **Always pass `--id` when steering a subagent.** Your own shell-outs carry
  `FIGARO_ARIA=<your id>`: you are statically attended to *yourself*, so a
  bare `figaro send`/`set`/`status` addresses you, not the subagent. The id is
  the only way to reach someone else.
- Raw mode (`-r`) streams output as it arrives (not buffered until completion like pi's `-p`). Log files grow in real time.
