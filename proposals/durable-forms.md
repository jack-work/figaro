# Durable forms: moving a form between stores, a design and a measured prototype

A form is already most of a durable object: one writer per form, every write
fsynced before anyone sees it, a version that moves on every real change,
conditional writes (`set --if-version`), and a version log (`form log`). What it
lacks is a home that can move: a form lives in the one store whose angelus
wrote it, and is reachable only through that angelus.

This proposal adds three things, in order: (1) an **owner record** per form, so
any node knows where a form lives and can forward to it; (2) a **migration**
protocol that pre-copies a form by streaming its versions to the destination,
then takes a short fenced cut; (3) later, **actions** on forms (registered,
deterministic handlers run on the owner). This PR carries step 0: the protocol
as a client-side prototype over today's verbs, with **no binary change**, and
the numbers it measured. The binary work (owner record, fence and forwarding
inside the angelus) would follow as a separate PR only if the shape holds.

## Protocol

Keys (the prototype keeps them under `place.`, outside `system.`):

| key | meaning |
|---|---|
| `place.owner`, `place.epoch` | the node that owns the form, and its ownership epoch |
| `place.lock` = `{to, epoch, until}` | the fence on the old owner |
| `place.moved` = `{to, form, epoch}` | the tombstone the old owner keeps after the cut |

1. **Pre-copy (no lock).** The destination D copies a snapshot of the source S
   form, then replays every later version from `form log --since` into its own
   copy. D trails S by one poll.
2. **Fence.** S's form takes `place.lock`. Every writer writes with
   `--if-version`, re-reads on "form moved", and treats a present lock as
   **MOVING**: retryable, back off, retry.
3. **Cut.** D replays up to S's final version, then writes `owner = D,
   epoch = e+1` as its first owned write; S writes the `place.moved`
   tombstone. Writers that read the tombstone forward to D.
4. **Rollback.** If D does not confirm, S clears the lock and keeps ownership
   at the same epoch. Ownership changes only by D's confirmed write and S's
   tombstone, and writes are refused in between, so no state is ever owned by
   two stores.
5. **Stale owners.** A write stamped with an epoch older than the tombstone's
   is refused, so a partitioned old owner cannot be written through.

## Prototype and measurements

`examples/form-move-proto/form_move_proto.py` starts two throwaway daemons in
isolated `FIGARO_STATE_DIR` / `FIGARO_RUNTIME_DIR` / `FIGARO_CONFIG_DIR` on one
machine (stores A and B) and runs five rows. Each row runs GREEN, then RED with
a deliberate break that must make it fail for the stated reason
(`run.sh` runs both). Measured with figaro 0.104.9 on a 2026-12 Linux build
host:

| row | GREEN | RED (break) |
|---|---|---|
| R1 1,000-key form, 5 writes/s writer, pre-copy + fence + cut (5 runs) | moved every time; **fenced window 219 / 242 / 245 / 253 / 268 ms** (all < 500 ms); 40 writes each, about 20 on A then all 40 on B, 0 lost, 0 duplicated, B's history starts with A's | no pre-copy stream: 20 writes lost, B's history does not start with A's |
| R2 a write during the fence | met MOVING 16 times, landed on B | writer ignores the lock: landed on A, lost to the move |
| R3 destination killed mid-cut | rolled back: lock cleared, A still owner at epoch 1, the next write landed on A | no rollback: lock stays, the next write is refused for 4 s |
| R4 a stale-epoch write after the cut | refused ("stale epoch 1 < 2") | old owner skips the epoch check: write accepted |
| R5 restart B's daemon after the cut | 18,043 bytes read back byte-equal | B's store wiped: not equal |

The fenced window is almost all CLI process start-ups (each verb is a fresh
`figaro` process, roughly 40-60 ms); an earlier cut of the script that made two
more calls inside the fence measured 315-661 ms. Inside the angelus the same
cut is one fsync on each side.

What the prototype does not show, and the binary work must: the fence and the
epoch check enforced by the angelus rather than by well-behaved clients; a
push subscription instead of polling `form log`; forwarding over the troupe
link instead of by the client.

## Run it

```sh
cd examples/form-move-proto
FIGARO_BIN=$(command -v figaro) ./run.sh
```

## Step 1: the store enforces the fence

The form's one writer now judges every data write against the placement keys,
in the same critical section as `--if-version`, so a client that ignores the
protocol can no longer write through a move:

| state of the form | a data write | a write that touches only `place.*` |
|---|---|---|
| `place.lock` with `until` ahead | refused, retryable: `form moving: to <D> (epoch <e>): retry` | accepted (the mover's cut or rollback) |
| `place.lock` with `until` passed, or unparseable | accepted: the move rolled back by expiry | accepted |
| `place.moved` present | refused for good: `form moved away: to <D> (form <id>) at epoch <e>: write there` | accepted |

The moved-away error reads "form moved", so a client that re-reads on that text
finds the tombstone and forwards; it is a distinct error from the version race,
so the store's own re-read loops do not retry it. Privileged daemon writes and
renames are not fenced. A boxed aria may not write `place.*`: a placement key
blocks every other writer's data writes.

Still client-side after this step: the epoch stamp on forwarded writes, a push
subscription for the pre-copy, and forwarding over the troupe link.
