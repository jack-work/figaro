# Forms: durable state, with and without a figaro

An **unbound form** is durable, versioned, forkable state with no agent
attached: a JSON tree whose every change is a patch in an append-only
channel. A figaro's form has always been exactly this: the only
news is that the primitive now stands alone. One id namespace covers
both: an id with the `@` sigil (`@a1b2c3`) is an unbound form; a bare
hex id is a figaro, which IS its bound form. Nothing ever converts
between the two: **binding forks**, and the form goes on living. Where a
verb takes either (`study`, `drop`), the spelling says which.

```
null form ──mint──▶ unbound forms ──fork+aria_id──▶ figaros
```

`state` and `form` are one command; both spellings work everywhere.

## Glossary

The one glossary for forms. Every other page uses these words in exactly this
sense.

| term | one line |
|---|---|
| **bound form** | A figaro's own form, addressed by the bare figaro id; its keys reach the agent every turn, and another figaro may study it. |
| **unbound form** | A form with no figaro, addressed by an `@` id: patchable, forkable, bindable, studiable. |
| **role** | An unbound form carrying `target-aria`; turn-shaped verbs reach whichever figaro it names at the moment of the call. |
| **default form** | The template `fig new` forks for every new figaro, minted from the default outfit and named in `default_form.json`. |
| **husk** | A form deleted while studied: tombstoned, sealed and unlisted, still read by its studiers until the last one drops it, then unlinked. |
| **outfit** | A named patch in `outfits/<name>.toml`, folded into a form at birth or onto a live figaro, and stored once per content version (`<name>@<hash>`). |
| **intrinsic** | A form a host publishes as part of itself (`<id>/runtime`, `<id>/queue`): derived, never persisted, gone with its host. |
| **catalog** | A live, daemon-scoped, read-only form: `@models`, `@plan-usage`, `@reaped`, `@troupe` and `@successions`. |
| **stump** | A form that cannot be forked or branched. Three today, as special cases: the null (ur) form, `@topology`, and the store behind `@models`. |

---

## Using forms without a figaro (state tracking)

**Mint.** Dressing is required, a form is born of its patch, and `fig form
new` never touches the default outfit. Two axes: `-O` names outfits, `-S`
carries keys.

```sh
fig form new -S name=deploy-tracker -j     # → {"form_id":"@a0000061",…}
fig form new -O focus -S ttl=1h            # an outfit works too; the daemon
                                           # MATERIALIZES it at the API
                                           # boundary, so the form holds
                                           # skills and credo: never a name
                                           # to be resolved later
```

**Read.** `fig form @a0000061` prints the nested tree; `-j` is already
its shape. `fig status @a0000061` answers the other question: what this
node IS (form, role, or figaro), its name and version, how many keys it
holds, and, for a role, where it points and whether that figaro is live,
dormant or gone. `fig form listen @a0000061` watches it live (deltas ride
`form.delta`; reconnect resyncs). Each delta names its form schema, which moves whenever
the rules for folding a patch change (2 since 0.53); a client of another
schema stops tracking and says so rather than fold it its own way.

**Write.** The same verbs a figaro's bound form uses:

```sh
fig set --id @a0000061 status.phase canary
fig form set --id @a0000061 status.phase canary     # the same, from the family
fig form delete --id @a0000061 status.phase
```

Or attend the form and drop the `--id`: `fig at @a0000061` binds your
shell to it (kind-agnostic; `fig at null` goes home). Writes are served
by the daemon without waking anything, a form has nothing to wake.
Concurrent writers serialize through the form's single writer (an actor
whose goroutine exists only while there is work, batching one fsync across
concurrent patches);
conditional writes (`if-version`) refuse when the bound form moved.

For conditional replacement of declared outfit fields on an existing role,
see [managed outfit application](managed-forms.md).

**Fork.** `fig form fork @a0000061 who=trial` duplicates the state at
that moment into a fresh `@id`. The parent stays fully patchable; later
patches to it belong to it alone; a later fork takes the later state.
A fork must carry a patch, a fork nobody can name is refused.

**List.** `fig form ls` shows FORM / NAME / TARGET / AGE / PARENT,
scoped by attendance: attending a form shows its subtree, attending a
figaro shows its nearest unbound ancestor's tree, attending nothing
shows everything. `fig ls -g` is the full genealogy: null at the root,
forms as grey-washed rows, figaros at the tails. Plain `fig ls` never
shows forms. Recency (AGE) is the newest record timestamp anywhere in
the node, read without waking anything.

**Remove.** `fig form rm @id` (`--recursive` to take live branches).

**What a plain form refuses.** Turn-shaped verbs, with the remedies:

```
$ fig send --id @a0000061 -- hello
error: @a0000061 is a form, not a figaro: this verb needs one.
  fig bind @a0000061                 birth a figaro from it
  fig set --id @a0000061 target-aria <figaro>   make it a ROLE, and this verb reaches the holder
```

---

## Using forms beside your figaros (integration)

**Bind: a figaro born of your form.**

```sh
fig bind @a0000061 -O focus     # fork the form; its state is the figaro's
                                # inherited prefix; prints both ids
fig bind                        # bind from the ATTENDED form
fig bind null                   # the naked figaro (below)
```

Bind **never rebinds your shell** (attend the printed id yourself) and
**never starts an agent**: the figaro is born dormant and wakes on first
use. That is where a missing provider fails: so `bind null` mints
fine, refuses its first turn, and is repaired by patching the provider
in through the same dormant write path:

```sh
fig bind null -j                        # → {"figaro_id":"a0000062",…}
fig set --id a0000062 system.provider anthropic
fig set --id a0000062 system.model claude-fable-5
fig send --id a0000062 -- hello         # first turn wakes it for real
```

**`fig new` is bind, sugared.** It forks the daemon's **default form**
(the pointer in `default_form.json`), binds, and attends: the one
attendance-moving birth. Reusing the same default-form node across
creates is what shares the rendered prefix and the provider's warm
cache; that reuse is deliberately load-bearing.

**`fig outfit reload`** flags the default form dirty and reads nothing.
`fig state outfit --refresh` and an outfit or default written through the
daemon flag it too, and so does every daemon start. The compute lands on the next `fig new`: unchanged files and an
untouched form no-op, a moved file hash remints, and a hand-patched
default form remints too: the lifecycle refuses to propagate an ad-hoc
patch to every future figaro. There is deliberately **no `outfit write`**:
outfit files are one-way sources of truth.

**A figaro's bound form is a form with a turn loop attached.** `fig set` on
a figaro projects the patch as a `<system-reminder>` into its next turn;
on a *dormant* figaro the write lands without waking it. `fig form
listen <id>` watches a figaro's bound form exactly as it watches a
form.

**Scripting.** Every form verb takes `-j`:

```sh
id=$(fig form new -S name=jobqueue -j | jq -r .form_id)
fig set --id "$id" jobs.next '"deploy-42"'
fig bind "$id" -j | jq -r .figaro_id
```

---

## The verb × species matrix

The canonical answer table. **Species is fixed at birth** (figwal node
marker); the resolver checks it before anything else.

| verb | `null` | unbound form `@x` | figaro (bound form) |
|---|---|---|---|
| `fig form new` | mints under it (that is what new is) | `form fork @x` duplicates | **refused**: "not an unbound form" |
| `fig bind` | naked figaro | figaro inheriting `@x` | refused (use `fig fork`) |
| `fig fork` |: | `form fork` | conversation fork (as ever) |
| `fig set` / `unset` |: | writes, wake-free | live: reminder next turn; dormant: wake-free |
| `fig form` / `state` |: | the tree | the bound form |
| `fig form listen` |: | live deltas | live deltas |
| `fig send` / `q` | attended-null: `fig new` path + autobind | role: **follows `target-aria`**, once, late, per call; plain: refused with the two remedies | the turn, as ever |
| `fig listen` |: | role: follows the target (banner `role @x → aria y`); plain: refused | transcript |
| `fig at` | home (drops binding) | attends the form | attends the figaro |
| `fig ls` | header | **never shown** | rows; form-born figaros show `@parent` in OUTFIT |
| `fig ls -g` | root | washed rows | tails |
| `fig form rm` / `kill` |: | removes | removes |

## Editing in the form pit

In a form pit, `c` on a leaf fills the `:` line with a `form set` for it.
The pit holds a replica (`api/form/replica`): an edit is on screen at once
and marked `pending` until the server's own delta for it lands; a refused
edit is taken back and the pit says why. Each edit carries the pit's client
id and a sequence number, so a resend after a lost answer is answered, not
applied twice. The form keys that table by the caller's authenticated
principal as well, so a writer can only ever collide with its own seqs. A refusal or no-op is remembered in memory only: after a
daemon restart a resent one is judged again, which the client sees as one
late answer (the owner's decision, 2026-11-02). That holds because a write with
a seq is unconditional: the form refuses one that also carries `Assert` or
`IfVersion`.

## Roles

A form carrying a **`target-aria`** key is a **role**, a stable name
for "whoever holds this job now". Duck-typed: the key IS the type, and
only unbound forms count (the key is inert on a figaro's bound form).

**Resolution is late, and per call.** `fig send`, `fig listen`, `hup`,
and the queue verbs against a role read the form THEN, a banner says
`role @x → aria y`, and reach whatever the key names at that moment.
Two invocations with a repoint between them land on two different
figaros: that is the succession property, not a race. Rules that keep it
honest:

- **The `form` namespace never redirects.** `fig form @role`,
  `form listen`, `set`, `at` address the role ITSELF: how you watch
  and repoint it. Attendance binds to the role's id; only the
  turn-shaped verbs chase the target.
- **Roles do not chain.** A `target-aria` naming another form is
  refused, not followed.
- **An open `fig listen` does not chase a repoint**: reconnect to
  re-resolve.
- Each role-targeted invocation costs one wake-free form read.

```sh
fig set --id @role target-aria a0000062       # repoint on succession
fig send --id @role -- status?                # reaches the holder, whoever that is now
```

**Succession, in one gesture.** `fig succeed @role -- <prompt>` replaces
the holder rather than just repointing. The role must already target an
figaro that exists, the predecessor.

```sh
fig succeed @role -- take over                       # a fresh successor, no turns; retire the old one in 10m
fig succeed @role --turn 9 --title "warden II" -- go # fork before turn 9; the title is the new mantra
fig succeed @role --turn head -- go                  # fork keeping every turn
fig succeed @role --successor <figaro> -- you're up  # a figaro that exists; nothing minted
fig succeed @role --ttl 0 -- go                      # kill the predecessor outright
fig succeed @role --linger 30m -- go                 # it keeps taking prompts for 30m, then is reaped
fig succeed @role --no-studies -- go                 # study only what it studied at --turn (fresh: nothing)
```

`--turn` says what the successor keeps: `empty` (the default) mints it with
no turns, so the prompt is its turn 1; `N` forks before turn N; `head` keeps
every turn. A fresh successor is the predecessor's board without its
history: its route, mantra, cwd, sandbox, tools, retirement, scopes and
fan-out keys, on the predecessor's outfit (or `-O`). It studies what the
predecessor studies now, with the same `--keys`; `--no-studies` keeps the
studies of the fork turn, and leaves a fresh successor studying nothing.

The successor is dressed for the seat, not for the turn it was cut at. Each
key comes from the first of these that sets it: the caller's `-S`/`-D`, the
caller's `-O`, the role's route keys, the role's `succession-policy.outfit`,
then the predecessor's board. Put both `system.provider` and
`system.model` on a role that names a route. The route keys are
`system.provider`, `system.model`, `system.max_tokens`,
`system.thinking_effort`, `system.thinking_budget`, `system.methods` and
`system.decide`: what picks where a turn goes and how it is asked. A role
carrying none of them leaves the fork on the route its turn was recorded
with. A role naming `system.provider` and no model, where no outfit or
caller names one either, drops a model that belongs to another provider so
the new provider's default applies; a provider with no default refuses the
succession and asks for `system.model` on the role.

The steps, each landing before the next runs: fork (or take
`--successor`); `demote` the predecessor beneath the successor, so its
branches outlive it (a successor not drawn under it stays put and the
earliest branch takes the place); prompt the successor, steering it if it is
mid-turn; cast it into the role and into every other role that targets
the predecessor (the report lists them); the predecessor drops them, its mantra gains
`SUCCEEDED: `, and it is retired with `--ttl` (default 10m, at most 1h) or
left answering for a `--linger` window, its `system.ttl` counted from now.
With neither flag the role's `succession-policy.linger` (a duration) is the
window; a role without one retires the predecessor in 10m.

**The successor's lifetime.** The successor takes the predecessor's
`system.ttl`, or the role's own `system.ttl` when that is shorter. A seat
never lengthens it: a finite predecessor's successor is finite even under a
seat with `system.ttl 0`, and the owner sets `system.ttl 0` on it by hand.
The daemon honours the role's value
only when the caller is the predecessor (or the owner) and the role was
minted at the root, not copied from another form: `system.ttl` is
owner-held, a figaro's tools may only shorten it, so a root-minted role's
value is the owner's word. A role minted before this rule, or a copy, gives
only the predecessor's lifetime. When the ttl is spent the sweep reaps it into
`figaro reaped` unless something holds it: a shell attending it, a recent
branch, or a branch running in a different sandbox.

Nothing is rolled back. `-j` prints the report (`failed_at`, `error`, and
every step that landed), and a failure lists the commands that finish the
job by hand. In the pager `:succeed` takes the same flags; when the
predecessor is on screen the pager attends the successor before the
predecessor is retired, unless `--stay`.

**Succession without anyone asking.** A holder whose `system.retirement`
says `action = "succeed"` is replaced by the daemon when its context reaches
the threshold: a final handoff turn, a successor minted clean (no fork) and
cast into every role the holder has, and the holder retired once the
successor's first turn ends. The daemon reads three things of each role:
`succession-policy.outfit` dresses the successor, the route keys above
override that outfit (roles that disagree on either stop the succession),
and `succession-policy.handoff-key` names the key whose value is the
handoff path (`handoff` when unset). `succession-policy` is
box-held: a box cannot pick the outfit the daemon dresses its successor in.
The whole flow and its failure modes are under `system.retirement` in
[cli.md](../cli.md).

**Study and cast.** `fig study [<figaro>] <@form>` subscribes a figaro to
an unbound form, and `fig study <figaro> <other> [--keys <prefix,…>]` to
another figaro's bound form; `fig drop` unsubscribes; `fig cast [<figaro>] <@form>`
(or `-O <names>` / `-S <k=v>` to mint the role born cast) points the role here AND
ensures the study, serialized through the figaro's actor loop. The
mechanism is the bound form's, generalized: every IR record stamps the
positions of the whole OBSERVED SET (own bound form plus studied forms), and
the provider translator derives each member's patch-fold between
consecutive stamps at translation time: folded into the provider IR
exactly as the form's transitions are, re-derived on every
retranslate, never baked into this figaro's records. Began/stopped
observing are stated IR marks; a studied form removed mid-observation
renders a tombstone; observation advances at main-record boundaries
(the stamp IS the moment of observation).

**Minting the pair in one gesture.** `fig new -C` mints a figaro and casts
it; `fig cast` with a FORM attended and no arguments mints the figaro for the
form in front of it. Same operation, two entrances. Which thing the dressing
dresses is decided by which thing does not exist yet:

```sh
fig new -C @role -O sonn5     # the role exists; -O dresses the FIGARO
fig new -CO reviewer          # no role named; -O mints the ROLE
fig new -CS name=x -- go      # mint both, then prompt
fig cast -O reviewer          # attending a figaro: -O mints the ROLE
fig cast                      # attending @form: mint a figaro to play it
fig cast -O sonn5             # attending @form: -O dresses the minted FIGARO
```

Two objects across two writers is not a transaction. A figaro that is minted
but not cast is reported as exactly that, with its id, and `-j` carries both
facts: `{"aria_id":…,"minted_figaro":true,"cast":false,"error":…}`.

**What a studied form SAYS at each event** is `system.study_incantation` on
the observer's own bound form, an object with any subset of `onstudy`, `onupdate`
and `ondrop`, or a bare string, which is `onstudy` alone. The phrase rides the block for that event as a `say` field; the
fact is rendered either way. `system.fork_incantation` is the same idea for a
branch's birth: a string, or `{"onfork": …}`. Unset means silence, which is
what a fork has always been. A malformed incantation costs its own phrase and
nothing else: a value that is neither an object nor a string is refused, a non-string field is dropped alone, an
unknown key is named, all of it in the daemon log, and the block it decorates
still renders.

```sh
fig set --id <figaro> system.study_incantation '{"onupdate":"the brief moved; re-read it"}'
fig set --id <figaro> system.study_incantation 'heed this form; it is your brief'
fig set --id <figaro> system.fork_incantation 'you are a branch; the trunk went on without you'
```

---

*Design depth: [../contributing/forms-design.md](../contributing/forms-design.md)
and [../contributing/roles-design.md](../contributing/roles-design.md)
(storage, hub routing, lifecycle internals). Spec of record:
`plans/forms-and-roles-v2.md`, in the repository, not in the binary.*

## Intrinsic forms

An **intrinsic form** is a form the harness publishes as *part of* a host
rather than alongside it. It is derived, never persisted, and dies with its
host.

"Intrinsic" is the load-bearing word: these are not attached to a figaro, they
are properties *of* one. Nothing mints them, nothing forks them, and no
`figaro set` reaches them.

The nearest neighbour is a **studied form**: it too is read from outside its
owner, but its history is written down, and a studier can be shown any window
of it from its study start. An intrinsic form is only ever live.

### The address grammar

```
<host>/<intrinsic>
```

| address | is |
|---|---|
| `<id>` | **shorthand for `<id>/state`** |
| `<id>/state` | the host's own form |
| `<id>/runtime` | what the figaro is DOING right now |
| `<id>/queue` | the messages accepted but not yet answered |

`state` is the reserved **identity segment**: it names the host's own form and
is implied, so `fig form show <id>` and `fig form show <id>/state` are the same
address in every respect. What "the host's own form" means per host kind:

- a **bound figaro** → its bound form
- an **unbound form** → that form's own state
- a **role** → the role form's own state, **not** its target's

A intrinsic is not mintable, forkable, bindable, or listed by `form ls`. It is a
projection its host publishes, and it dies with its host.

### Using them

Every form verb works on a intrinsic, because a intrinsic *is* a form. That is
the whole argument for making the queue one rather than inventing a
queue-shaped notification:

```sh
fig form show <id>/queue      # the queue as a live tree
fig form show <id>/runtime    # the turn disposition
fig queue --watch             # the same, spelled for the queue
```

They push. `form.delta` carries a `intrinsic` field; empty means the identity
segment, which is what every form delta on that wire has always meant, so an
older peer that ignores the field reads exactly what it read before.

An intrinsic dies with its agent, so a figaro woken from dormancy publishes a
new one whose versions start again at 1. Every delta and every read of an
intrinsic carries an `incarnation`, increasing across the daemon's lifetime, and
a mirror orders on (incarnation, version): a newer incarnation means re-read, an
older one is ignored. Without it a client watching across a hibernation took
the new form's deltas for replays and kept the last turn's verdict on the bar
while the figaro worked.

### `<id>/runtime`

| key | meaning |
|---|---|
| `turn.state` | `idle`, `accepted`, `committing`, `thinking`, `tooling` |
| `turn.id` | the in-flight turn |
| `turn.since` | unix ms of the last transition |
| `turn.reason` | the verdict, carried only into `idle` |
| `inflight` | accepted and not yet answered |
| `epoch` | the inbox generation queue ids belong to |

`turn.done` is unchanged and still fires. What the intrinsic adds is the
**interstitial** states, which a one-shot notification structurally cannot
carry: a client that was not listening at the moment can still resync to them.

### `<id>/queue`

`order` carries FIFO (a form is a map, and a map has none); each message is
`items.<id>.{text,sender,state,at,merged,into,turn}`.

A message never blinks out of existence on its way through:

| state | means |
|---|---|
| `queued` | in the inbox, deletable |
| `committing` | lifted by the drain loop, not yet in the IR |
| `committed` | it is a message now; `turn` names which |
| `merged` | folded into another by an interrupt; `into` names the survivor |
| `dropped` | deleted by the user |
| `drained` | cleared by a hangup |

`committed` rows are retained briefly so a client can hold the message on
screen until its own transcript has adopted the turn — which it knows, and
which the daemon must not have to know per-client.

## `@reaped`: what the ttl sweep soft-deleted

`@reaped` is a catalog like `@models`: derived from the sidecars, held in
memory, read-only. One entry per reaped group, keyed by the root the delete
would start from:

```
items.<root>.{nodes, at, purge_at, mantra, bytes, over_budget}
grace_hours
budget_mb, min_hours
bytes
```

`nodes` is every node the group holds (the root first or not; order is not
meaningful). It changes when the sweep reaps or purges, and when a node is
restored (`figaro reaped restore`; `runtime.reaped` is the daemon's, so no hand edit does it).
`bytes` is what the group's nodes hold on disk, the segments of every channel
they own; the top-level `bytes` sums the groups. `purge_at` and `grace_hours`
appear only where an age cap or a kill deadline applies; under
`[memory] reaped_budget_mb` with no cap a group has no date, and
`over_budget` marks the groups the next sweep purges for size. `budget_mb`
and `min_hours` appear only when a budget is set.

## `@successions`: handovers in flight

`@successions` is a catalog like `@reaped`: read-only, held in memory, kept
across restarts in `successions.json` in the state dir. One entry per figaro
handing over under `system.retirement` with `action = "succeed"`:

```
items.<old>.{phase, deadline, successor, roles}
```

`phase` is `handoff` while the final turn runs and `ramping` while the
successor's first turn does. `deadline` is unix milliseconds; the sweep fails
a succession that is past it. The entry goes when the succession completes
or fails; a failure's reason is on the old figaro, at
`system.succession_failed`.

## `@models`: the model catalog

`@models` is the daemon's catalog of model metadata, one form for every figaro.
It is a stump in the store: its patches are its truth, its version survives a
restart, and a cold daemon answers from it before any network. Every poll
restamps it, so once its form channel rotates the sealed segments are
dropped (the active segment's watermark holds their state); a reader behind
that floor reseeds from the snapshot. It refuses every write from a client.
A `$FIGARO_CACHE_DIR/models.json` left by an older daemon is imported as its
first patch, then removed.

```
<provider>.models.<model>.{name, context.default, context.long, max_prompt, max_output, images,
    max_prompt_image_size, max_prompt_images, tools, reasoning, hidden, endpoints, src.<field>}
<provider>.{ir, refreshed_at, attempted_at, error}
```

It is keyed by provider, then model: the same model id under two providers is
two entries, and a miss under one never borrows another's. Every provider's
list lands in this one shape, read through that provider's mapping (see
providers.md, "The model catalog"). A field nobody stated is absent;
`src.<field>` says who stated it: `api` (the provider's list), `mapping` (a
fact figaro ships, such as Anthropic's windows for aliases its list never
names) or `config` (the provider file). `hidden` is a provider's own word
that a model stays out of pickers.

`ir` is the shape's version. A reader ignores the models under a provider
whose `ir` is not its own, and the daemon drops such a provider at boot
along with any key that names no provider; the next listing writes it back.

| fills it | when |
|---|---|
| the daemon, every 30 s | each configured provider (the provider files, else every built-in) whose entry is older than its `catalog_refresh` |
| daemon start | each provider whose listing is older than its `catalog_refresh`, or never landed |
| `figaro provider login` / `logout`, `figaro models --refresh` | that provider, or all of them, at once (`angelus.models.refresh`, an admin verb; `--refresh` waits up to 35 s) |
| a want for a pair it lacks, or a provider older than its `catalog_refresh` | the daemon refreshes that provider in the background; a want never waits |
| a failed refresh | records `error` and `attempted_at`, keeps the last good entries, retries after ten minutes |

The daemon wants the pair on its own whenever it reads a figaro's metrics, and a
client asks (`angelus.models.want`) when its own lookup misses.

```sh
fig form show @models         # the catalog as a live tree
fig models                    # the same, as a table, with each provider's age and last error
```

**A client derives a figaro's context percentage itself:** it mirrors the
figaro's bound form and `@models`, and looks up the bound form's `system.provider` ×
`system.model`. `system.max_context_tokens` on the bound form wins outright, and
`system.context_tier = "long_context"` selects `context.long`. A model switch
is a bound form delta, so the bar follows it with no round trip; a catalog fill is
an `@models` delta, so a bar showing tokens alone gains its percentage the
moment the fill lands. `aria.Metrics` carries the token count, never the limit.
The lookup is `api/models.ContextLimit`, the one implementation the daemon's
`status` and `list` use too.

A client that misses deltas reads `figaro.form` with `since` set to the
version it holds, and gets the patches since then, or a full snapshot when
the form no longer holds them.
