# Reclamation: what figaro holds in memory, and how it lets go

**When to read this.** You are changing `internal/angelus` (the hub, the sweep),
`internal/store` (the row caches), or tuning `[memory]` in `config.toml`. Or a
daemon is bigger than you expect and you want to know which of several caches is
holding it.

The short version: **a figaro's liveness is a memory decision, invisible to
anyone attached to it.** Attending does not wake. Listening does not wake. Going
dormant does not disconnect a client, kill a background job, or lose a frame.
Waking resumes the stream mid-flight.

## What a live figaro costs

Measured on two real figaros, not estimated
(`internal/angelus/realaria_probe_test.go`, env-gated, removed in c0431eb4;
`git show c0431eb4^:internal/angelus/realaria_probe_test.go` to run it again
against a *copy* of a store):

| holder | a0000021 (2556 msgs) | a0000022 (1760 msgs) |
|---|---|---|
| **decoded IR** (`cachedLog`) | **12.5 MiB: 86%** | **14.3 MiB: 63%** |
| composed UI (`aria.Server`) | 2.0 MiB: 14% | 2.4 MiB: 10% |
| translations, per provider | 1.2 KiB: 0% | 6.0 MiB: 26% |
| form | 48 KiB | 43 KiB |
| **total** | **14.5 MiB** | **22.7 MiB** |

The decoded IR runs **4-5x its encoded bytes** and dominates. Two consequences
that are easy to get backwards:

- **Synthetic data lies about this.** Uniform small prose messages make the
  composed UI look like 1.5x the decoded IR. On real figaros it is 0.2x: tool
  calls and large results inflate the IR far more than the projection of them.
  Any claim about which holder dominates has to be made against a real store.
- **Translations are wildly variable.** Kilobytes on a single-provider figaro,
  megabytes on one with a provider switch in its lineage.

## Three layers reclaim, each owning only its own

| layer | drops | trigger | where |
|---|---|---|---|
| **figwal** | a lineage's in-RAM head; buffers flushed then unloaded | `IdleUnload`, 5 min | `figwal/xwal/store.go` `evictIdle` |
| **backend cache** | decoded IR, translations, bound form, meta | `EvictIdle(live, dormantAfter)`, refuses anything live | `store/xwal_backend.go` |
| **agent** | the whole agent: composed UI, goroutines, provider binding | `Registry.Hibernate`, `dormant_after_minutes` | `angelus/registry.go` |

They cascade: hibernate drops the agent → the figaro stops being `live` → the
backend sweep can now reach its caches → figwal unloads the head beneath that.
Each layer only reclaims what it owns and never has to know about the one above.

**That cascade is the whole argument for hibernation.** `EvictIdle` always knew
how to drop the 86% row and was *forbidden* to while an agent was live, because
one `cachedLog` is shared between the writing agent and concurrent readers.
Hibernation is not a separate memory feature; it is the unlock.

## The endpoint outlives the agent: `ariaHub`

The inversion everything else rests on. The **angelus** owns each figaro's hub:
the router for its methods and the set of connections following it; the agent
is a producer the hub binds. See `angelus/hub.go` and `angelus/endpoint.go`.

- Creating a hub is a map entry, on the first call naming the figaro. It
  constructs **no agent**.
- The hub is the agent's **only** subscriber, so the agent's subscriber set is
  always ≤1 and lifetime-independent of any client. `Agent.OnTeardown` carries
  the unbind, because the endpoint must survive the agent and therefore cannot
  be owned by it.
- Following is per-(conn, figaro): one connection on the endpoint may follow many
  figaros, and every push names its figaro.

Requests route on liveness. `rpc.MethodNeedsAgent` classifies the surface:
`figaro.read`, `figaro.context` and `figaro.form` are pure functions of
the store and are served from it while the figaro is dormant; everything else
wakes. **Default is `true`**, a method added later and left unclassified wakes
rather than being answered from stale bytes, because a needless restore costs
milliseconds and a stale mutation costs correctness.

## Hibernation

`Registry.Hibernate` is `Kill` minus the deletion. What survives is the feature:

- **pid bindings**, so a bound shell's next bare prompt lands on the same trunk
  rather than minting a new figaro;
- **the hub**, so attached terminals stay connected;
- **background sessions**, which live on the daemon (`Angelus.Sessions`), keyed
  by figaro id as scope. `figaro kill` reaps them via `KillScope`; hibernation
  deliberately does not. Deletion takes its children; dormancy does not.

The sweep's predicate is only what it needs to be:

```
state == "idle" && now - max(LastActive, AgentSince) > dormant_after
```

Notably absent: bound pids, attached clients, running sessions. Each would have
made hibernation impossible for exactly the figaros that cost most, a terminal
left open all afternoon is the common case, and each is gone because what it
protected moved elsewhere.

The clock is `idleSince`: the later of the last **turn** (`LastActive`) and
the moment **this agent was built** (`AgentSince`). Both matter, and reading
only the first was issue #22. A wake by a method that is not a prompt
(`figaro.queued`, `figaro.study`) leaves `LastActive` where the last message
put it, so a sweep keyed on it alone reclaimed the woken agent on the very
next tick, and whatever woke it woke it again: with the 0.29.0 pager polling
`figaro.queued` twice a second, that was one restore per sweep interval per
attached terminal, 6,598 restores in one log window, and a cold provider
cache on effectively every turn. The poll is gone (the queue is pushed as a
form since v0.35.3), and the clock now says what the comment here always
claimed: a wake buys a full dormant window, because restore is O(history)
and undoing it on the next tick costs more than the memory it saves.

### A restore is never anonymous

Every wake carries the RPC method that needed the agent: `FigaroInfo.WokeBy`
(empty for a figaro born rather than restored), on the `restored figaro` log
line as `woke_by`, and in `figaro list -j` beside `agent_since`. The sweep
reads it too: reclaiming an agent that was woken and never took a turn is
ordinary once (`figaro queue` on a sleeper), but the second consecutive time
it warns and names the method:

```
reclaimed an aria that keeps being woken without a turn; something is polling it
    aria=a0000023 woke_by=figaro.queued consecutive=2 held_for=15m0s
```

That line is the instrument #22 lacked. If it appears, find the client
issuing that method on a clock; do not add an attachment guard to the sweep
(`ariaHub.Attached` says why).

**There is no fourth state.** A reclaimed figaro *is* `dormant`; the vocabulary
stays `dormant | idle | active`. "Was it reclaimed or never loaded" is a
*reason*, not a state.

### The race that matters

A prompt can arrive between the sweep's decision and the teardown. `Hibernate`
holds a `retiring[id]` flag mirroring `killing`, re-checks `Info().State` is `idle`
immediately before teardown, and keeps the id published until teardown
completes so a concurrent restore cannot build a second agent against a
still-sealing log. **Losing that race costs a skipped reclamation, never a
dropped prompt.**

## The IR window

`cachedLog` keeps a *tail window* and falls through to the inner log below it,
with identical semantics either way. See `store/cached_log.go`.

**A window, not an LRU, deliberately.** The access pattern is: append, translate
the tail past a watermark, render recent turns, occasionally page backward on a
scroll. That is a window, a slice header and a counter: where an LRU would be
a map, a list, per-entry bookkeeping and a second lock for the same reclamation.
Backward paging is served from the store by the angelus reader without touching
the window.

Two findings that shaped it, both from benchmarks:

- **Trimming on every append cost 4.4 µs and 51 KB** against 308 ns and zero
  allocations unwindowed, a 14x regression on the daemon's hottest write path,
  since each compaction copies the window. Compaction is batched behind a slack
  allowance (362 ns, zero extra allocations). Construction still compacts
  *exactly*, since that is the moment the whole log was just materialized.
- **Row count is the wrong bound.** Dropping 80% of *rows* released 26% of
  *bytes*: a long agentic conversation puts short prose at the head and large
  tool results at the tail. So `ir_window_mb` is the knob to reach for, and
  `ir_window` is a row-count safety.

Entries are sized from `Entry.EncodedBytes * irDecodeInflation`. Sizing from the
decoded struct was tried and abandoned: guessing allocator rounding for every
string, slice and boxed map value came out **3x low**. The encoded size is known
for free at decode, and the ratio is stable enough (4.0x and 5.3x on two real
figaros) that one constant beats a model.

### Reading only the tail

`xwalLog.TailBudgeted` reads **backward** from the channel tail and decodes only
what it keeps, because `xwal.ReadAt` is random access by LT and a record's
encoded size is known *before* it is decoded. Opening a 2000-message figaro:

| | time | bytes | allocs |
|---|---|---|---|
| unbounded | 23.0 ms | 7.03 MB | 54,109 |
| `budget=256KiB` | 5.0 ms | 1.35 MB | 11,827 |

Beware one number when profiling this: **figwal's `OpenNode` costs ~27.5 MiB of
transient allocation the first time a figaro is opened**: loading the lineage
head, and ~0 on every open after. It dominates a wake and is figwal-side, not
ours. Cold reads through a trimmed window are cheap once that head is warm.

## Who controls the caches

The reaper says *when*; the cache decides *how*. `Backend.TrimResident(live,
keep)` is reached through an optional interface, the same pattern `idleEvictor`
already uses, and skips live figaros for the same reason.

The window **also self-trims on append**, because a log growing through a long
autonomous turn has to be bounded now rather than at the next sweep, and that
needs no goroutine, which keeps the daemon on **one sweep clock**. A second
timer inside `internal/store` would be a second scheduler with no shared view of
liveness.

The cache is otherwise invisible: `cachedLog` satisfies `Log[T]`, so consumers
cannot tell whether a row is resident. `store.Snapshot` was deleted for exactly
this reason: it returned the cache's own backing slice when the log happened to
be materialized, which made "all of it is in RAM" free at the call site and
therefore load-bearing everywhere. Consumers that want a suffix call
`store.TailAfter`; one that genuinely needs every entry calls `Read` and pays
for the copy.

## Configuration: `[memory]` in `config.toml`

Daemon policy, not conversation state, so it lives in `config.toml` and never in
an outfit or the form.

```toml
[memory]
dormant_after_minutes  = 15   # 0 disables reclamation entirely
sweep_interval_seconds = 120  # floored at 1s
keepalive_minutes      = 1440 # default system.keepalive; 0 = none
fork_idle_minutes      = 120  # an ad hoc fork a figaro made goes this long after its last use; 0 = never
own_fork_idle_minutes  = 1440 # the same for one a person made
succeeded_idle_minutes = 1440 # a succeeded holder goes this long after its last use
succeeded_max_hours    = 168  # and this long after the handover at the latest; 0 = no such end
reaped_grace_hours     = 168  # reaped figaros wait this long; 0 = delete at once
reaped_budget_mb       = 0    # 0 = none; set, purge oldest-reaped past the budget and
                              #   reaped_grace_hours becomes an optional age cap (0 = none)
reaped_min_hours       = 24   # under a budget, nothing reaped more recently is purged for size
max_live_arias         = 0    # 0 = unbounded; SOFT cap
ir_window_mb           = 4    # 0 = unbounded; the knob that matters
ir_window              = 0    # row-count safety, floored at 64
soft_limit_mb          = 2048 # the daemon's heap ceiling; 0 = none
actor_linger_ms        = 2000 # how long a form's writer waits before leaving
handle_idle_minutes    = 0    # figwal head unload; 0 = figwal's default (5m)
form_patch_window      = 2048 # resident decoded patches per form; 0 = all
segment_cache_mb       = 32   # raw figwal payloads, whole process; 0 = none
```

**`ir_window_mb` defaults to 4 now**, not unbounded. The decoded IR is 63 to
86 percent of a real figaro's footprint, so leaving the one bound that governs
it switched off meant every figaro anyone touched kept all of it.

**AND THE NUMBER NOW MEANS REAL BYTES** (2026-08-19). `ir_window_mb` used to be
denominated in an ESTIMATE of decoded bytes: encoded size times a factor of 5,
where the factor measures 1.13x on the largest figaros and about 1.30x across the
whole store. A window believing it held 4 MiB held about 0.9 MiB, so it evicted
roughly 4.4x earlier than its number claimed. The factor is now 1.35 (chosen
above the measured 1.30 so a budget under-holds) and THE DEFAULT DROPPED FROM 4
MiB TO 1 MiB, WHICH IS THE SAME REAL MEMORY AS BEFORE. `TestTheEstimateMatchesTheHeap`
compared what the store estimates against what dropping the window frees: 0.96
(it needed a real store and was removed in 453c4464).

**AND THE DEFAULT IS THE STORE'S, NOT THE CONFIG'S** (2026-08-19). It used to
live in `internal/config` and reach the store through three calls in the
daemon's boot path, which meant a `store.NewXwalBackend` built anywhere else,
`figaro doctor`, every test, any future embedding, was UNBOUNDED. The store
now bounds itself at construction (`store.DefaultIRBudgetBytes`,
`store.DefaultTranslationBudgetBytes`) and these keys TUNE it: a key you do
not set is a key that leaves the store's own bound alone, and an explicit `0`
is still a real answer meaning unbounded. Measured on a 400-message figaro of
8 KiB messages: 16.4 MB resident unbounded against 5.7 MB bounded.

**`soft_limit_mb` is a ceiling AND a licence.** Go collects harder only as it
approaches, so a high one leaves the runtime no reason to hand memory back:
a live daemon measured 115 MB allocated against 416 MB of `heap_sys` under
the 2 GiB default. Lowering it is the one-knob answer to a daemon holding
too much, paid for in GC cycles. `GOMEMLIMIT` in the environment always wins.

**`form_patch_window` is the store's last unbounded retention, closed.** A
form kept every patch it ever took, decoded, for the life of the process.
Below the window `PatchesBetween` re-reads from the log, which costs a walk
and happens only on a cold retranslate; the hot path is still a zero-copy
view. Trimming COPIES the tail rather than re-slicing, because the published
array is shared by construction and a header into the middle pins all of it,
and it copies only across a slack allowance, because copying per write is
the O(history) cost the view exists to avoid.

**`segment_cache_mb` is the bound the other three sit on.** `ir_window_mb`,
`translation_window_mb` and `form_patch_window` all cap DECODED copies of
bytes figwal was holding raw and without any limit: opening a channel used to
copy its whole history into memory, so one `fig ls` on a 515-figaro store
retained 116 MiB with no figaro loaded. figwal now loads a segment's payloads
on the read that lands in one and drops them, least recently used first, at
this budget. The same listing retains 48 MiB at the 32 MiB default and 17.6
MiB at 4 MiB, so residency is a dial. A dropped block costs only the next
read of it, because the file has every byte; `doctor mem` prints
`segment-cache=X of Y` beside `loaded-heads`, and **loaded-heads stopped
being a proxy for memory** -- a head now costs its index, not its history.

**Three clocks, one policy.** `dormant_after_minutes` evicts agents and their
caches, `handle_idle_minutes` unloads figwal's in-RAM heads, and
`actor_linger_ms` is how long a form's writer goroutine survives a drained
queue. They enforce the same intent at three layers and should be set
together or not at all. The last two must be set BEFORE the store and the
forms open, which is why they are package-level and armed in `runAngelus`
rather than read per call.

`max_live_arias` is soft by design: a figaro mid-turn counts toward it and is
skipped, because hitting a number is never worth killing a turn. It logs once
per situation when it cannot be met, and exempts anything woken in the last
minute.

## Disk: form history retention

Memory is residency (recency and budgets, above). Disk is retention:
reachability, one collector, on its own goroutine (`angelus/retention.go`),
five minutes after boot and hourly, never on the sweep loop.

Unit: a sealed segment of an unbound form's `form` channel. Pins: for every
child of the form (a figaro or form born from it), its `.fork` base minus one,
the last version it reads from the form. A segment holding no pin goes; the
newest sealed segment and the active one never do. Pins are read and the
drop made under one tracked read lock (`xwal.Trunks.Retain`), so no birth can
land between them. Conversations and outfit stumps are not collected: translation windows still
fold their patch ranges. A form below the oldest study start in its study
index keeps those records whatever its policy.

A dropped middle segment leaves a `.hole` stub; reads inside it fail with
`disk.ErrCompacted`, `Form.PatchFloor` reports the top of the highest hole,
and `Form.StateAt` answers from the watermark of the segment holding the
version. Detach and Export over a hole copy from the child's pin, not record 1.

```toml
[store]
gc = "off"   # default: retain everything; "dry-run" logs what would drop; "on" drops
```

Dropping a segment makes every version in it unreachable: a fork point
there, and `Form.StateAt` of any version in it. Every fork point is kept
by default, so turning gc on for a store needs the owner and a reviewer,
after reading that store's dry-run report. `figaro gc` does not run this
pass; it chooses figaros through `internal/gc` (one selector, plan and apply,
reaping through kill's path).

## Disk: merged form history

`gc` takes a closed segment only when everything in it lies below the oldest
study start, so one figaro that has studied a form from its birth keeps all of
it. The merge (`XwalBackend.MergeForms`, `figwal/disk/merge.go`) works between
the held versions instead. In the closed segments of an unbound form, all but
the newest, every run of versions nobody holds becomes one record: the net
patch, with the run's last version in `_idx` and its length in `_span`. A
closed segment without a held version joins the run before it and its file is
removed. Versions keep their numbers.

Held: each study's start, what each studier was shown last (and whatever it was
shown since its newest study row), fork points, checkpoint marks. `full`,
`system.retention.mode = "none"`, `last:N` and `system.retention.keep` (30 days
on a `short` form) keep what they cover. A form with a studier that cannot be
read, or that is owed everything, is left alone.

What a reader meets: a single version inside a run answers `disk.ErrCompacted`
(`Form.PatchesBetween`: `store.ErrBelowFloor`), the state at a held version and
at the end of a run reads as before, a study window that touches a run is told
as the net difference marked resync, and `figaro form log` shows the run as
`v12..v340`. `XWAL.RunAt` and `RangeRuns` read runs, `ReadAt` never does.

The pins are read again under the cut lock before the swap. Steps: write
`<segment>.merge`, fsync, rename over the segment, fsync the directory, remove
the joined files. A kill after any of them leaves every held state readable;
the next pass finishes.

```toml
[store]
merge = "off"   # default; "dry-run" logs what would be saved; "on" merges, hourly, after gc
```

The first merge raises the store to generation 5, which 0.105 and older refuse.
Merged details do not come back: copy the store first if they may be wanted.
`scripts/formbloat` makes a store of large forms and measures both passes.

## Disk: node directories nothing names

A node directory in any channel with no `.node` marker in the main channel,
no pending move or removal plan naming it, and a `.fork` base is unreachable:
a fork that crashed before its marker, or data a removal should have taken.
The daemon looks for them once at boot, holding the store's writer lock and
before it serves anything; no other opener does.

```toml
[store]
node_sweep = "dry-run"   # default: log each path it would remove and a count; "on" removes; "off" skips
```

A plan it cannot read or parse, or a marker it cannot stat, keeps
everything: the sweep is skipped, or that directory is kept, with a warning.

## Disk: short history on queue forms

A form carrying `system.history = "short"` (written by the owner or an ancestor, refused on a conversation-bound form) checkpoints every 64 records, keeps two marks, and counts as `system.retention.mode = "marks"` unless that key says otherwise, so the hourly retention pass (`[store] gc = "on"`) drops the records below the older mark. Its own `system.checkpoint.*` keys still win. `"full"` keeps every record, `"studied"` keeps only what a studier may still be shown, `"last:N"` the last N records; every policy but `"full"` still keeps everything from the oldest study start, and a deleted form still studied (a husk) counts as `"studied"`.

The same pass deletes `queue.<id>` entries in state `done` or `cancelled` whose `state_at` is older than the grace, on those forms only. It runs whatever `gc` says.

```toml
[store]
queue_grace_days = 7   # default 7; 0 keeps finished entries
```

## Disk: request copies of idle figaros

`translations-v2/<provider>` holds, for each record, the bytes a provider is sent. When a figaro has written no record for `request_copies_days`, the hourly pass drops its rows; the catch-up of its next message makes them again. It runs whatever `gc` says. Reading a figaro does not count as use.

Not every row can be made again. The thinking of an answer carries a signature that exists only in the row, and an old reminder may have been worded differently. So the pass makes each row again first. It drops the row only if it comes out the same and its record alone was enough to make it. All others, the rows with reminders among them, go to `.aside` in the same directory, one JSON line for each record: a later release may word a reminder differently, and old form history may be gone. The catch-up takes it from there. `Clear` removes the directory and `.aside` with it, so thinking a provider has refused does not come back. Once the rows are back, a later pass removes `.aside`, unless the figaro has forks: a fork born while the rows were gone reads it too.

Rows that a fork reads stay. Rows of an encoding this build no longer writes are dropped with nothing kept, because the next send would clear them. A channel is skipped as long as no figaro has loaded a provider that writes its encoding since the daemon started.

```toml
[store]
request_copies_days = 7   # default 7; 0 keeps all rows
```

## Seeing it

`figaro doctor mem [-j]` reports live figaros, resident handles, resident IR rows
and bytes, figwal's loaded heads and segment cache, open endpoints, attached clients, sessions, goroutines and the heap.
It names out loud the state in which idle eviction can free nothing (every
resident figaro having a live agent).

`net/http/pprof` serves on `$FIGARO_RUNTIME_DIR/pprof.sock` when `FIGARO_PPROF`
is set: 0600, same trust boundary as `angelus.sock`. Off by default: pprof's
handlers stop the world and leak argv, and this daemon is long-lived.

```sh
FIGARO_PPROF=1 figaro …
go tool pprof -http=: 'http+unix://$XDG_RUNTIME_DIR/figaro/pprof.sock/debug/pprof/heap'
```

`scripts/hibernate-demo.sh` is the same thing with your own eyes: N seeded
figaros, a `figaro listen` pane on each, an aggressively short dormancy window,
and the counters as the sweep runs. What to look for is two numbers at once -
`live=0` with `attached-clients=N`.

## Known gaps

- **Side-channel suffix seeks are O(log N), not O(1).** The main channel is
  identity (main-LT == channel-LT), so `ReadFrom` seeks directly; translations
  and the form binary-search. figwal already builds a main-LT index for
  `Lookup`, and exposing a "first channel-LT at or after this main-LT" query
  would remove the search. `TODO(perf)` in `store/xwal_log.go`.
- **The form patch list is not windowed.** It holds the bound form plus every
  patch. Measured at ~45 KiB, so this is design tidiness, not a memory win.
- **The first `fig ls` on a 515-figaro store takes 2.7 s and nobody knows why
  yet.** It is NOT the segment scan: figwal now opens only the newest segment
  of a node (the rest on the read that lands in them), and the wall time did
  not move. Measured in-process, the whole listing is ~390 ms (topology and
  labels 302 ms, recency 84 ms), so most of that 2.7 s is somewhere between
  the CLI and the daemon's list handler -- meta sidecars, JSON, or the boot
  it races. Profile the daemon-side handler before believing any story about
  it, including this one.
- **Memory-pressure triggering does not exist.** The time rule and the cap are
  the only policies. Add one only if measurement demands it.
