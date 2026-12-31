# Figaro architecture

The durable shape of the system. Conventions drift: when in doubt, read the
source named here and trust it over this file.

## Three roles, one binary

- **CLI** (`internal/cli`): what the user runs. Connects to the daemon's endpoint
  and renders the stream.
- **Angelus** (`internal/angelus`): the long-running supervisor (single
  instance via flock). Owns the registry of figaros, the **endpoint** each figaro is
  reachable at, the daemon-wide session registry, pid bindings, and
  `figaro.list`/`create`/`kill`/`attach`. Survives shells. `figaro rest` stops
  it; [cli.md](../cli.md) says when the next command respawns it.
- **Agent** (`internal/figaro`): one per figaro (= one conversation), and
  **transient**. Owns the figLog (IR), the form, the tool registry, and
  the turn loop. Mutations funnel through its **inbox** (an event queue), so
  there is exactly one writer to the form and the log: e.g. a `figaro
  set` arriving mid-turn is serialized, not raced. Form *reads* need no
  inbox: snapshots are immutable and published atomically (see the form
  section).

An agent is a memory decision, not an identity. It is built on demand and
reclaimed when idle, while the figaro's endpoint, bindings and background jobs
outlive it: so "the figaro" and "the agent serving it" are different lifetimes.
See [reclamation.md](../contributing/reclamation.md).

## The IR: `internal/message`

The conversation's source of truth: an append-only log of `message.Message`
(stored via figwal, NDJSON segments). Provider wire formats are *derived* from
it and cached; the IR is canonical.

A `Message` has a `Role` (`user` | `assistant` | `tool_result` | `system` |
`system.interrupt`) and `[]Content`. Content `Type` is one of `text`,
`thinking`, `tool_invoke` (assistant calls), `tool_result`, `interrupt`,
`image`. Messages also carry `Patches` (form mutations riding on a tic),
optional `Usage`, `Model`/`Provider`, `StopReason`, and a monotonic
`LogicalTime` (LT). The IR is provider-agnostic: it holds **no** provider
secrets: notably no Anthropic thinking *signature* (that lives only in the
provider's wire cache; see Provider layer).

### Tool imagery

An `image` block on a tool_result tic carries `ToolCallID`/`ToolName`, naming
the call that produced it (`message.ToolImageContent`). The IR keeps the
association and each encoder decides placement: the Anthropic encoders nest the
image inside the matching `tool_result` block, while the Responses encoder
trails it in the following user message with a caption, because a
`function_call_output` there is a plain string. `message.ToolImagesByCall` is
the single index both Anthropic encoders share, and it deliberately refuses to
claim an image whose call has no `tool_result` in the same message, a claimed
image renders inside a block that never renders, i.e. vanishes.

**Size is a durability constraint, not a taste one.** The tic is ONE figwal
record, and a record that does not fit inside a WAL segment fails the append
and takes the turn with it. So:

- `config.InlineImageBudget()` is the single policy point: two thirds of
  `store.segment_size`, capped at the provider ceiling (~3.5MB base64, past
  which the APIs refuse it anyway). It moves with the store geometry rather
  than being pinned to the smallest legal configuration.
- `tool.FitImage` (in `internal/tool/image.go`) makes a picture fit rather than
  dropping it: pass through → scale to 1568px (Anthropic's own downscale
  threshold) → PNG → JPEG down a quality ladder → shrink 25% and retry. The
  ladder's ORDER follows the source: lossless-in prefers PNG out, JPEG-in
  prefers JPEG out. Resizing is only taken when it actually saves bytes.
  Pure Go (`golang.org/x/image/draw`), no CGo.
- `read` fits at ingest; `harvestToolImages` in the turn loop enforces the
  shared per-message budget and re-fits anything a parallel round squeezed.
  Dropping is the last resort and is always ANNOUNCED in that tool's own
  result text, with the true reason.
- A rescale emits a coordinate factor (`Multiply coordinates by N`) so a model
  clicking what it sees can map back to the real screen. The turn loop's
  second-pass note says FURTHER, because it composes with the ingest note.

## The form: `internal/form`

Per-figaro key→JSON state. Two namespaces:

- `system.*`: harness-reserved. Providers read these directly
  (`system.credo`, `system.model`, `system.cwd`, `system.cache_control`,
  `system.thinking_budget`, `system.thinking_effort`, …). **Hidden from the
  agent**: `form.Render` skips any `system.` key.
- everything else: surfaced to the agent. On the tic where a key changes,
  `Render` projects it as a `<system-reminder name="<key>">…</system-reminder>`
  text block (templated if a template exists, else the bare value). This is
  how the agent learns its `aria_id`, `mantra`, skills, etc. A boot patch
  stamps runtime fill-ins each first turn (`system.cwd`, and a
  non-system `aria_id` so the agent can address itself on the CLI).

### Representation: immutable tree, atomic publication

`Snapshot` is a **two-word handle on an immutable AVL tree** with structural
sharing (`tree.go`, lifted from `github.com/jack-work/pstate`), not a map:

```go
type Snapshot struct {
	root    *node   // immutable, shared between snapshots
	version uint64
}
```

- `Clone()` is the **identity function**. It used to deep-copy every value on
  every read (per RPC, per turn, inside `formString`).
- `Apply` **path-copies**: only the O(k·log n) nodes on the touched paths are
  new; every other subtree is shared with the receiver. A patch that changes
  nothing returns the receiver *pointer-identically*, and `State.Apply` then
  does not even mark the bound form dirty.
- `Diff` (`diffTrees` in `form.go`) walks only the nodes the two trees do not
  share, a **pointer-identity short-circuit**: `prev == next` proves a whole subtree is unchanged, so a
  one-key delta costs ~10 node comparisons on a 1024-key bound form. The
  short-circuit is a pure optimisation: the algorithm is correct without it,
  which matters because AVL rotations move nodes.
- Read through `Get`/`Has`/`Len`/`All` (lexical key order); construct from a
  map through `FromMap` (**the seam**: the only constructor); `AsPatch()` is
  the Set-only patch of every entry.
- `Value` (`value.go`) holds the caller's **exact bytes** (`raw`) plus a
  canonical form (compacted, object keys sorted recursively) used **only** for
  `Equal`, computed lazily on first comparison and memoised. Nothing ever
  rewrites stored bytes. That is what keeps the form channel byte-identical
  while making equality semantic: a value that changes only in key order,
  whitespace or escape spelling compares equal and fires **no**
  `<system-reminder>`. Numbers compare by literal token, so `1` and `1.0` are
  different edits.
- **A semantically-equal `Set` is a no-op that keeps the OLD bytes** and returns
  the same root pointer. So never ask "did this key change?" with
  `bytes.Equal` against the stored value: it will answer yes forever. Ask the
  bound form: `cur.Apply(candidate).Diff(cur)`.
- `MarshalJSON`/`UnmarshalJSON` emit and read the **flat object** form
  (`{"key": value, …}`, keys lexical). Three things consume it: the reducible
  form channel's watermark/state records in the figaro store (see
  [store.md](store.md): those are content-hashed), the `figaro.form` RPC
  response, and `State.Save`'s the form channel when a State is opened with a
  path (the agent opens with `""`, i.e. in-memory only). `MarshalJSON`
  delegates to `encoding/json` over a `map[string]json.RawMessage` and never
  hand-rolls the object: `encoding/json`
  compacts a raw message and rewrites `<`, `>`, `&` as `\u003c`, `\u003e`,
  `\u0026`, and that post-processing is part of the bytes already on disk.
- **The custom codec is charged twice.** `encoding/json` re-scans a marshaler's
  output and pre-scans an unmarshaler's input: ~2x on a 15KB bound form, for
  identical bytes. Hot paths (`internal/store/form_watermark.go`, `form.Open`, `State.Save`) call
  `MarshalJSON`/`UnmarshalJSON` **directly** to skip it;
  `TestSnapshotDirectCodecMatchesEncodingJSON` pins that the two spellings
  agree. Re-measure with `scripts/formbench-go.sh` if the question returns.

`State` (`state.go`) publishes `{snapshot, dirty}` as one immutable value
through an `atomic.Pointer`, so readers (the `figaro.form` handler,
`Agent.formString`/`formInt`, all on RPC goroutines) are **lock-free** and
always see a complete bound form. Writers need not be the drain loop:
`Agent.applyFormPatch` → `writeForm` → `State.Apply` runs from any goroutine.
The durable write is serialized by the form's actor in the store, and
`State.Apply` publishes the in-memory result with a CAS loop over the
immutable snapshot. (Before the pointer, `State.snapshot` was a plain field
read with no happens-before edge, a genuine data race, 11 reports per `-race`
run.) `Save` clears the dirty flag with a single non-looping CAS.

Outfits (`internal/outfit`) assemble a form patch from outfit NAMES and the
layers they declare, defaulting to `config.toml`'s `default_outfit`
([outfits.md](outfits.md)). Names and data are separate axes: `-O` takes names,
`-S`/`-D` take keys and removals, and the daemon resolves the names once, at
its API boundary, so nothing below reads a file. `fileName`/`dirName` tables load file bodies as
content envelopes (`{frontmatter|content, filePath}`): skills come in this
way (`skills.<base>`), so the agent sees a skill's frontmatter and reads its
body on demand. Bundled first-party skills merge under the user's by name.

## The wire protocol: `internal/rpc`

Per-figaro request methods: `figaro.qua` (prompt), `figaro.context`,
`figaro.interrupt`, `figaro.set`, `figaro.form`,
`figaro.queued`, and `figaro.read` (catch-up/paging). Angelus includes
`figaro.create`/`fork`/`promote`/`kill`/`list`/`attach`,
`pid.bind`/`resolve`/`unbind`, `aria.read`, `aria.page`/`context`/`form`
(the same reads addressed by figaro id), and status/binding persistence.

`aria.read` answers one page, capped at 1000 entries whatever the limit asks,
and names the next LT in `next_from`. Anything that wants the whole figaro
(`export`, the CLI-side turn resolution behind `attend <id>:N` and `status`)
goes through
`sdk.Angelus.IRAll`, which walks `next_from` to the end; a single call there
is issue #23 again.

The transport is NDJSON-framed JSON-RPC 2.0 over one endpoint per daemon. A figaro
method names its figaro in `params.figaro_id`. A connection follows a figaro
after `figaro.follow` or a prompt there; reads never subscribe. Follow, call
`figaro.read` for initial state, then keep reading notifications, each of which
names its figaro.

Figaro methods are served by the **angelus**, not by the agent, and answer
whether or not an agent is resident: `rpc.MethodNeedsAgent` decides which
methods are served from the store and which wake the figaro. See
[reclamation.md](../contributing/reclamation.md).

### Caller identity: `x-internal-figaro-id`

Every request carries the **calling figaro's** id in a reserved params field
(`rpc.CallerKey`), injected by both client hops (`WithCaller`) and read back by
`CallerOf`. It rides in `params` and not in a top-level `meta` because the
envelope belongs to **jkrpc**, an external module: `Client.Call` takes
`(method, params, result)` and `HandlerFunc` receives only `(ctx, params)`, so
an envelope slot would cost a jkrpc API change, a release, and a signature
change to every handler: to carry one string `params` already carries.

Injection is generic rather than a field on each request struct because
`figaro.context` and `figaro.form` send **nil** params; there would be
nothing to embed in, and those methods must still be attributed.

This is **not** the target-selection rule. Selection is
`--id > FIGARO_ARIA > pid binding` and answers *which figaro am I talking about*;
caller identity answers *which figaro am I*, and only `FIGARO_ARIA` can: `--id`
is an argument the caller chose, and a pid binding says which figaro a shell is
*attending*, not that it is one.

### Attribution: who sent each part of a message

A user message is **not always one submission**. Consecutive prompts drain and
fold into one message, and they may come from different callers. `Content` and
`livedoc.Node` therefore carry a **`Sender`**, and `aria.Turn` carries
**`InquirySegments`**: the opening question split by who asked it.

`Turn.Inquiry` is unchanged and remains the canonical *text* (search, selection
hashing, the mantra seed and height estimation all want one string); the
segments are the attribution layer over it.

What the sender is recorded as:

| caller | `Sender` |
|---|---|
| authenticated figaro | its id |
| **the duke** (end user) | the target figaro's `duke-title`, else `user` |
| explicit label (`FIGARO_CALLER`) | bare, e.g. `ci-bot` |
| unknown | empty |

The pager draws every sender (`figaro <handle>` for a figaro). The model sees
only a figaro's: every provider puts a
`<system-reminder name="sender">figaro <handle> (<short id>)</system-reminder>`
in the same user message, just before that figaro's text, through the channel
form-state reminders use. It is built from the id alone, so the bytes never
change between renders, and the text itself is sent as typed. The duke's and a
label's prompts go to the model as typed: recorded history cannot tell a label
from a `duke-title`, and both name the owner's side.

**The duke is the end user**: the person the agent serves, as distinct from an
figaro or an anonymous script. Their name does not live in shell config: an
*interactive* CLI sends a **placeholder** in `x-caller`, and the agent resolves
it against the **target figaro's** form key **`duke-title`** (default
`user`). Set it in an outfit:

```toml
duke-title = "alice"
```

`x-caller` is a **typed ref**, not a string, and that is a security property
rather than tidiness: `FIGARO_CALLER` only ever populates `label`, so no value
of it can produce `duke: true`. The guarantee is a type, not a reserved word.

Only an **interactive** process presents the duke: the same TTY signal that
decides the binding policy: so a figaro's shell-out cannot speak as its master
by accident. A figaro that deliberately allocates itself a terminal still can,
which is why authorization reads the endpoint's principal and never the duke.

`aria ` is a **reserved prefix**: `SanitizeLabel` strips it, so
`FIGARO_CALLER="aria 999"` renders `999` and cannot impersonate proof.

Blocks fold into **runs**: one block per run of consecutive submissions
with the same sender and principal, joined by a blank line. So the common case (one sender, or none)
is one block, and a message with no senders encodes **byte-identically** to
before, which matters because the provider wire cache is keyed by LT and holds
signed thinking blocks.

On screen: **one `> input` header** for the whole question however many people
wrote it, each segment prefaced by its sender in the dim register block
timestamps use, indented to sit under the prose.

### Authorization: `internal/authz`

**Admission is per listener.** A connection carries the principal its
listener's authenticator stamped, and nothing in params can change it:

| listener | authenticator | principal |
|---|---|---|
| CLI endpoint (`angelus.sock`) | `Peercred.Admit`: `SO_PEERCRED` on the unix socket | `user:<uid>`; another uid only through `[authz.peercred] uids`. Off linux, any unix peer is the daemon's uid. A non-unix peer is refused. |
| web endpoint (`[endpoint.web]`) | per upgrade request, `authn = "upstream"` or `"bearer"`; any other value and the endpoint does not start | upstream: the edge's `Remote-User` / `Remote-Groups`, scoped by `[authz.upstream] issuer`, trusted only on that socket and never on the CLI endpoint's path. They are read once, at the upgrade, so the connection ends at `[endpoint] edge_follow_max_age` (default 1h) with a `endpoint.lapsed` notice and the reason in the close frame; the pager dials the edge again and follows on, judged on the groups the edge names then. `[endpoint.web] max_conn_age` (default 8h) ends any web connection the same way. bearer: a session bound at the upgrade, closed at the token's expiry unless the client sends `endpoint.present` with a fresh token for the same principal first (the SDK does, at 80% of the token's life); a connection holding no issuer session (an api key, or an upstream edge with `reverify`) answers `endpoint.present` with code -32021 and the client stops presenting. An upstream connection with `reverify` verifies the forwarded bearer once, at the upgrade, and is not closed at its expiry: it ends at `max_conn_age` or `edge_follow_max_age`, because closing it at expiry would end every web session each token lifetime with no way to renew on the edge's path. A bearer starting `fgk_` is an api key (Troupe api keys, below) and goes only to the key table; anything else goes only to the issuers. A service may also name the user it acts for (On behalf of, below). |
| box endpoint (`[sandbox.boxes.<name>] endpoint`) | `authz.BoxAdmit`: every caller is the box, whatever its uid; seated only if the policy binds it | `sandbox:<name>@local:box`. `local:box` is not a host, so no issuer or api key can mint it. |
| node endpoint (`[endpoint.tls]`) | `peer.Endpoint.Admit`: mTLS against `[peers.<node>]` | `node:<id>`; a forwarded caller is its bearer, verified again against `[[authz.issuers]]` or, for an api key, this node's key table, and refused when neither applies; a delegating service is forwarded as its bearer plus the user it names, checked again against this node's `[[authz.delegation]]` |

**Issuers.** `[[authz.issuers]]` lists the identity issuers this node
trusts (`issuer`, `jwks`, `userinfo`, `audience`, `types`, `users`,
`clients`). A token goes to the issuer its `iss` names and is verified
there. Every principal and group an issuer or the edge produces carries
the issuer's scope, its URL without the scheme:
`user:alice@auth.example.org`, `sandbox:figbox@auth.example.org`, the
group `figaro-admin@auth.example.org`. The scope is derived, so an
issuer cannot take another's names, and two issuers with one scope are
refused. Policies name the scoped spelling; one that grants an unscoped
user (other than a uid) or group still loads, and each such name is
logged with what to write. The retired single `[authz.bearer]` table is
refused by name.

**On behalf of.** A trusted service can act for a human it has already
gated. `[[authz.delegation]]` lists the service (`principal =
"service:figchat-gateway@auth.example.org"`) and the users it may act
for (`users = ["user:alice@auth.example.org"]`, the service's own
issuer only); nothing is delegable until the owner writes it. At
`authn = "bearer"` the service presents its bearer and
`X-Figaro-On-Behalf-Of: <name>`, the bare name its edge calls
`Remote-User`; the endpoint scopes it into the service's issuer and either
seats the connection as that user or answers 403 with the reason. A
refusal never falls back to the service principal; a request without the
header is the service as itself. The upstream endpoint refuses the header.
Over the node endpoint the entry node sends the service's bearer and the
name in `Passage.on_behalf`, and the owner node applies its own list.

The effective principal is the user: its seat, its grants, and the
sender recorded on messages (the user's name, whatever the params
assert; the figaro claim is dropped). The service's verbs are a ceiling
on those grants: `read`, `listen`, `send`, `fork` and `use` on
`sandbox:local`. `kill`, `set`, `admin` and every other verb are refused,
and so is a send or fork that carries a form patch, outfits, a seat, an
abdication or non-harness context keys, so no write to `system.*` rides
in on a send.

**The owner on the web.** `[authz] owner_principals` lists users who
count as the owner in two ways, and only when a service of this daemon
acts for them (`owner_principals = ["user:alice@auth.example.org"]`):
they pick models for any figaro, boxed or not, and they hold the owner's
policy grants (the owner role's bindings and `owner:self`), which the
delegation ceiling above still caps. Nothing else: every other owner
check (owner-held keys, outfits that carry authority, fork bounds and
lifetime clamps, fan-out caps, the topology, `form.apply`, reroute)
treats them as any delegated user. Exact principals only: each must
parse, be a user scoped to an issuer, of no other node, and not be the
owner itself; an empty, glob or repeated entry fails the start. It is
read at start, like `owner`. Logs, refusals and the message sender name
the user. The same user calling without a delegation is only itself, and
a peer node acting for a listed user gains nothing here.

**Every call is decided.** `authz.Guard` wraps the whole handler map with
`authz.Enforce`: each method maps to one verb (`api/rpc/verbs.go`; an
unclassified method fails `TestEveryMethodHasAVerb`), checked on
`aria:<id>` when the request names a figaro and on the daemon otherwise.
`figaro.hello` is exempt; `figaro.list` is served and drops the rows the
caller may neither read nor list before it pages (a row held by `list` alone
comes back bare), and `node.resolve` answers only the refs
the caller may read. A call that reaches a second resource
checks it too: `study` reads its form, `cast` sets its role, `lineage`
reads `against`, `kill -r` needs `kill` on every figaro it takes, and
`kill --keep-children` needs `kill` on each child it lifts plus the receiving
parent's consent (`adopt`), and never waits for it. A prompt or
`figaro.follow` subscribes the connection only where the caller holds
`listen`. Denials are JSON-RPC **-32020** with the reason verbatim. A request
for a figaro another node holds is forwarded before this node's policy runs,
and the owner decides it (the node endpoint, under "JSON-RPC surface" in
`ARCHITECTURE.md`).

Ids are resolved before the policy sees them, and a prefix resolves only
among figaros the caller may read, so resolution cannot list or expand an id
the caller could not read.

**The policy** is TOML at `[authz] policy` (relative to the config dir):
roles of permissions (`[roles.<name>] permissions = [...]`), bound to
principals by `[[bind]]`. A permission is `verb:selector`
(`send:role:@a0000042`, `read:owner:self`, `*:*`); the verb ends at the first
colon, and either side may be `*`. Selectors are `aria:<id>`, `role:@<form id>`,
`owner:self`, `lineage:<id>`, `sandbox:<name>`, `sandboxed:self`, `unboxed`,
`troupe:<name>`, `outfit:<name>`, `pool:<name>` and `lease:self`. The last two
go with the verbs `lease` and `say`, which a troupe cannot lend. A role's permissions are kept canonical: duplicates and
any another covers are dropped, then sorted by verb and selector. The
`{ verbs, on }` tables of 0.59 and earlier are refused, and the error spells them as
strings. `grants` is the old name for `permissions` (and for the `[figaros]`
ceiling's key): 0.64 still loads it, logs one warning per load naming the
new key, and refuses a table that sets both; the next release drops it. The
troupe policy reads the same names. With none
configured, the owner holds every verb and nobody else holds any. The owner
is the daemon's own principal unless `[authz] owner` names another
(`"user:1000"`, the person at a house-mode host whose daemon runs as uid
`figaro`); a named owner also takes the operator paths (managed fan-out,
studying a figaro, a trusted traceparent) and the troupe ledger's owner of
this node, and the daemon's uid then holds nothing a policy does not give it.
`outfit reload` and `angelus.configure` reload it; a file that fails to
load leaves the previous policy in force. `owner:self` reads `minted_by`,
which the birth record writes once and nothing rewrites. `unboxed` is every
figaro whose `system.sandbox` is exactly empty or `local`: any other value is a
box (a configured box, one since removed from config, the removed `bwrap`), and a form
the store cannot read is a box too. Lent to `troupe:<name>`, it keeps a
troupe's reach off the node's boxes.

**Moves and consent.** Promote, demote, `@topology` and placement are plans
the topology guard checks: `kill` on every node whose position changes, and
`adopt` on every aria or form that receives a node, unless the caller owns
it (never through a box endpoint), or the node goes back under its history
parent. Without `adopt` the move parks on that parent as a proposal.
`figaro adopt <parent>` lists them to its adopt holders, and to a proposer
its own, showing only ids the caller may read: a side of a move the caller
cannot read prints as `…`, and only the parent's owner and adopt holders are
told how many moves they cannot read. Someone with `adopt` there
accepts or refuses it. Accept admits the proposer again (a revoked key, an
expired token or a peer that left refuses it) and checks the move as the
proposer, with the grants it holds then. A move that needs two parents'
consent is refused. Proposals live in memory: they lapse after a day, or
sooner with the proposer's admission (the endpoint's connection age, its token
or key's expiry), a restart drops them, each parent holds 16, and one
proposer holds 4 on a parent and 64 in all. `adopt` must stay out of a troupe policy until every member runs
a release that knows the verb.

**Seats.** A seat (`figaro succeed`, or `figaro.seat` from a caller) needs
`kill` on both the predecessor and the successor, and on nothing else. A
labelled figaro may therefore seat any figaro it may kill, whether or not
that figaro is its fork, and the seated successor may then take the
predecessor's roles. The predecessor's other children move under the
successor on the strength of `kill` over the predecessor alone, as with
demote. The daemon remembers the seats it applied only until it restarts;
a cast refused for a forgotten seat says to run the seat again.

**Sandboxes.** `use` on `sandbox:<name>` is checked at create, fork, bind,
import and `figaro.set`, on the dressed form or, for a birth pinned by a box's
`children`, on the box it is pinned to. A figaro minted by a sandbox principal
is pinned to that sandbox, or to its `children` box when it sets one; a set,
a fork's patch or a cast's role patch that names a sandbox the caller holds no
`use` on is refused, so a box cannot move or mint anything out of its box. `form.create` and `form.bind` with a
parent need `read` on it, since the new form starts as its copy.

**Box principals.** With no policy file, each box that has an endpoint is bound
to `create`, `use` on `sandbox:self` (its own box) and every figaro verb but
`admin` on `sandboxed:self`: the figaros and forms whose `system.sandbox` is that box.
Figaros in one box share its files and processes, so the box is the unit a
policy can separate; a figaro moved out of the box leaves the box's reach.
A policy file binds boxes itself, with the same two selectors. A box
writes only the `system.` keys `boxWritable` lists (`internal/angelus/box_keys.go`):
sampling knobs, tags, cwd, sandbox, the decision provider and model. Among those it may not write, the daemon dereferences
`system.environment.*` (a directory it writes wire logs to),
`system.decide.base_url` (a URL it sends a credential to), `system.methods`
(keys it writes for the figaro). Open keys are its own except `target-aria`, and a
test fails on any open key the daemon reads that no one has classified. That holds for set, prompt, cast, create, fork and
form.create/bind; values from outfits it names are the owner's. A box may not
import, and the cwd it sends at birth is never looked up on the host. An
unbound form a box mints, by `form.create` or by `cast` with a role patch, is
held in that box (`system.sandbox` stamped by the daemon, which the box cannot
change), at most 256 per box. A role held in a box points only at a figaro in
it: `set`, `cast` and `form.create` refuse any other `target-aria`, the CLI
refuses to follow one, and `form ls`, `ls` and `status` name the box. Shell
bindings stay admin-only, since they are keyed by a pid and a box has its own
pid namespace; `figaro new` inside a box prints the id instead of attending. Under `local` a `system.cwd`
the caller names is a host path and needs `use` on `sandbox:local`.

**Runtime keys.** Everything the daemon writes for its own bookkeeping lives
under `runtime.*` (`runtime.forked_from`, `runtime.studies`,
`runtime.tombstone`, `runtime.checkpoint.marks`, `runtime.succession_warned`,
`runtime.retired`, `runtime.failure.*`, `runtime.reaped*`). No caller writes there, the owner
included; `figaro retire` asks through `system.retired`, which the daemon
records at `runtime.retired`. A store from before is moved once, at the first
open (store generation 3): one rename patch per form, so history keeps the old
names, and readers fall back to them for one release. `figaro doctor normalize
--from <store>` does the same to a stopped store, and `--revert` moves the keys
back for a figaro from before (generation 2). Folding the librettos into their
forms at the first open makes a store generation 4: a figaro from before
refuses to open it, and no aria moves between it and a node from before, in
either direction.

**Owner-held keys.** The registry in `api/form/registry.go` lists them, and
[key-writers.md](key-writers.md) prints the list per writer class (owner,
lineage, runtime). Among them are `system.provider`, `system.model`,
`system.credo`, `system.tools`, `system.environment` (where wire dumps go),
`system.decide.base_url` (where a provider credential goes), `system.ttl`,
`system.keepalive` and `system.retired` (when the sweep deletes a node and its
subtree; `system.retired` is a request the daemon records at `runtime.retired`). They are set or removed only by the
owner: the local endpoint, an in-process call, or the owner's principal. Every
other caller, a box included, is refused at set, prompt, cast, create, fork
and form.create/bind. The one exception is `system.retired` for a box, on
the figaros in that box, so `figaro retire` works inside one. `system.tools` lists the tools a figaro may use; `[]` is
none, unset is all, and a value that is not a list is none. It is enforced
where tools are offered to the model and again where a call runs, so a
forged call to an unlisted tool is refused. Owner-held does not bind an
unboxed figaro whose tools include bash or process: those tools reach the
local endpoint as the owner (issue #57).

**Figaro scopes.** `system.scopes` narrows what one figaro may do. It is a
protected key: the owner writes it, or an ancestor figaro through its box
endpoint, and a figaro gives only what its own effective set covers. Its value
is a list of `verb:selector` entries in the policy syntax. A figaro's effective set is the
policy's `[figaros]` ceiling, intersected with `system.scopes` of each aria on
its lineage, top first. An aria that sets none narrows nothing for figaro's
verbs and holds none of anyone else's: `egress:`, `cred:` and any verb figaro
does not know reach a figaro only when every aria on its lineage writes them,
and the ceiling, when set, allows them. A figaro with no scopes anywhere holds
no such verb. In a set, `aria:self` and `lineage:self`
mean the aria the set is written on. A call that names a figaro this node holds is
allowed only when both its principal and the figaro's effective set allow
it; a call naming no figaro, or one held elsewhere, is decided by its
principal. `figaro scopes <id>` shows each level, the ceiling and the
effective set, and so does `figaro.scopes`.

**Key paths, parent and children.** A scope may end in `#<key-glob>`:
`write:lineage:self#system.thinking_*`, `read:parent#comments.**`,
`write:*#system.**`. In a glob `*` matches within one dotted segment and `**`
any number of segments. A glob may instead name a writer class from the key
registry, `@self` or `@lineage` (`figaro doctor keys` lists each key's
class): `write:aria:self#@self` reaches every self-class key on the figaro's
own form. A keyed scope reaches only the keys its glob matches:
a `figaro set` is checked key by key, a set key needing `write` and a removed
one `delete`, and the whole patch is refused if any key is not reached. A
keyed `read` opens no whole-form read; it lets `figaro study <id> --keys <glob>`
study the keys it names, and a study is refused for any other. `write` is the
name of `set`, which still parses: an old `set:X` means `write:X` and
`delete:X`. Two selectors are relative to the figaro holding the scope:
`parent` (the figaro it was drawn under) and `children` (every figaro below
it, not itself). A scope on `runtime.*` is refused: only the daemon writes
there. A figaro writing another's `system.scopes` gives only what its own
effective set covers, key globs included.

**Shapes on write.** Every row of the key registry names the shape its value
takes (`figaro doctor form-keys` lists them). A write, the owner's included,
is refused when it leaves a key it reaches outside that shape: the registered
key it names, the one above it (`system.retirement.action` is judged as all of
`system.retirement`) and those below it (`system.fanout` as each of its
fields). A bad value the write does not reach does not block it.

**Child policy.** `system.child_policy` on a figaro (same writers as
`system.scopes`) is an object of key paths to values, self-, lineage- or
owner-class (an owner-class key only when the owner writes it), that is
written into the birth patch of every fork of it. It is applied
at birth and never kept linked: changing it touches no living child. A
policy is refused when written if a child born of the figaro as it stands
would carry a value outside its key's shape; a leaf it carries is judged as
the key it lands under. A policy may give `system.fanout.max_children` up to
the figaro's own (refused above it when written; a child born after the
figaro's own was lowered gets the figaro's own), and what it gives beats the
cap of 0 a figaro's fork is otherwise born with. When it
is unset, a fork made by a figaro is born with `system.scopes =
["send:parent", "read:aria:self", "write:aria:self#@self",
"delete:aria:self#@self"]`: it can report to its parent, by id or by any role
that resolves to it, read its own form, write and remove its own self-class
keys, and nothing else, until someone holding a grant on it widens it. Its
plain keys (its mantra, its notes) need no grant at all. Its lineage, owner and runtime keys stay out of its reach. A fork the owner makes keeps its
parent's scopes as before.

`system.grants` was the key's old name; it is now an owner-held
object of other grants (see `system.grants.outfits` in
[permissions.md](permissions.md)). The first open of a store by a build
that knows this moves a list at `system.grants` to `system.scopes` on every
board that has no `system.scopes`, once, and marks `grants-moved` in
`schema.json`. A board holding both keeps the list, logged at open, and its
scopes fail closed: every call naming the figaro, or a figaro below it, is
refused until the owner unsets `system.grants`. `figaro grants` and `figaro.grants` are the old names of the
command and method; each level carries its set under both `scopes` and
`grants`.

A provider must read the effective set from `figaro.scopes`, not the raw key:
the key holds only that aria's own narrowing. A `*` verb means figaro's verbs
only, never `egress:` or `cred:`, whoever writes it; so that no reader takes it
for more, `figaro.scopes` spells every `*` verb out as figaro's verbs, one
entry each. A value that does not parse is
refused on write, and one stored before holds nothing. A figaro that moves to
another node writes its effective set into its own key first, so leaving its
ancestors behind does not widen it.

```toml
[figaros]
permissions = ["read:*", "send:*", "*:lineage:self", "egress:*"]
```

The claim is the CLI's stamp (`FIGARO_ARIA`). On the local endpoint with
`[authz] peer_check` on, a call from a figaro's tool cgroup carries that
figaro whatever it stamps, and is never the owner
([peer-check.md](peer-check.md)); otherwise a tool can drop the claim and be
judged by its principal alone: the owner on the local endpoint, the box in a box.
A claim only ever narrows, with one exception, the figaro's own board: a call
proven to come from a figaro (its tool cgroup on the local endpoint, or a claim
the box endpoint keeps) sets and removes its self-class keys outside `system.*`
and `runtime.*` on that figaro's own form with no grant from the policy or
its scopes. `name`, `role-name` and `aria_id` are not among them, nor is any
owner, lineage or runtime key or a key above one. A patch that names any of
those, or outfits, and a write to any other form (its parent, its fork, a
role it holds), is judged as before, which under `protected_keys = "open"`
means by grants alone. The host endpoint proves no figaro: its callers are host
services and their claims bind nothing. The box endpoint cannot tell the figaros
in one box apart, so a forged claim there reaches a sibling's own-board keys.
On the box endpoint a
claim counts only for a figaro that runs in that box; any other (an unknown
id, another box's figaro, an unboxed one) is dropped and the call is judged
as the box. `[sandbox.boxes.<name>] figaro_claim = "required"` refuses those
calls instead, and any call through that box's endpoint that names no figaro.

A refused read hides the aria as one the caller cannot read (not found, and
dropped from `ls` and prefix resolution); other refusals are -32020 naming the
figaro and its effective set. Each refusal at the guard logs one
`authz: figaro refused` line at info in the daemon's log, with the figaro,
method, verb and resource; allowed calls log nothing. `[[fence]]` tables are
gone: a policy that still carries one is refused at load. A fence that denied
every figaro is the `[figaros]` ceiling without those permissions; one that let
only some figaros in is the ceiling without them plus those figaros' own
`system.scopes`.

**The credo is fixed at birth.** `system.credo` is the system block, so a
change rewrites the head of every request and drops the prompt cache. It is
set by the outfit or the birth patch of `new`, `fork -S` or `succeed`; once a
figaro has a message that is not ceremonial, a `set`, `unset`, `state
outfit` or a prompt's `-O`/`-S` that would change it is refused, for the
owner too
(`internal/angelus/credo_birth.go`). The same value again is not a change.

**Box providers.** `[sandbox.boxes.<name>] providers = [...]` names the
providers a figaro in that box may run on. Anything else is refused where the
provider is resolved: at birth, at wake, on a rebind, and for a decision
asked by the box or for a figaro in it. A box with an endpoint must set it; see
below.

**Box outfits.** `[sandbox.boxes.<name>] outfits = [...]` names the outfits
a box may dress in. A box naming any other outfit is refused at create, fork,
set, prompt, cast and form.create/bind. Whatever mints a figaro from the box
names a listed outfit, or is refused with the list: create and form.bind
always, and a fork unless it is a head fork of a conversation, which carries
its parent's dress. No implicit default. A box with no `outfits` list
dresses in `default` only, at every one of those calls and whether or not
the call claims a figaro. The owner is never limited by it.

**An endpoint needs both lists.** A box with a `endpoint` and no `outfits` or no
`providers` list gets no endpoint: the daemon logs "box endpoint refused" naming the
box and the missing list, and opens the other endpoints. A list of exactly
`["*"]` allows any outfit or any provider, logged when the endpoint opens; `"*"`
beside names is a config error. A box without an endpoint needs neither.

**Host endpoints.** `[sandbox.boxes.<name>] host_endpoint = "<path>"` opens a second
socket for a box with an endpoint, for services on the host (a chat backend, a receipt
worker) rather than processes in the box. The daemon tells the two apart by
the socket a connection came through, never by what the caller says. A
host-endpoint caller is the box's principal, `sandbox:<name>@local:box`, so it is
exactly as strong as the box: every grant the box holds, it holds. The box's
`figaro_claim = "required"` binds only its in-box endpoint; host-endpoint calls are
answered without a claim, and a claim on one counts by the same rule as in
the box. The host endpoint must sit outside every box's endpoint directory, since a
box reaches its own; the daemon refuses one inside any of them.

**Box children.** `[sandbox.boxes.<name>] children = "<box>"` pins into
`<box>` every aria born from a figaro in that box: a fork of one of its
figaros, by anyone, and a new, mint or import by a caller that is the box's
principal or claims one of its figaros. What the parent's form or the call
names does not change the pin. A call through the owner socket that claims no
figaro (`env -u FIGARO_ARIA`) is the owner's own and is not pinned. The caller
needs `use` on `<box>`; without it the birth is refused, not pinned home. A
pinned fork drops its parent's host `system.cwd` unless the call names one.
If the form of the figaro a birth comes from cannot be read, the birth is
refused.

A successor is pinned the same way. It lands in a box only when an outfit it
is dressed in (passed on succeed, the role's `succession-policy.outfit`, or
else the predecessor's own outfit) sets `system.sandbox` to that box, the
caller may dress in the outfit (granted to it, and on its box's `outfits`
list), and the caller holds `use` on that box. A succession the daemon runs
is judged as the predecessor's box with the predecessor's claim, and fails
when that box holds no `use` on where the successor would land.

The owner can move a child afterwards with an ordinary write. `<box>` must be
another declared box that sets no `children` of its own, so children's boxes
neither chain nor cycle.

**Box purge grace.** `[sandbox.boxes.<name>] purge_grace = "1h"` is how long
a reaped or killed figaro in that box waits before it is purged, in place of
`[memory] reaped_grace_hours` and `kill_grace_hours`. Its reaped and killed
figaros still count against `[memory] reaped_budget_mb`; the budget may purge
a reaped one sooner, never a killed one, which keeps its deadline. A kill asking for a
longer grace gets the box's; `kill --now` still purges at once.

**Decisions.** `figaro.decide` is the `decide` verb, with `send` sufficient.
Bound to an aria it needs that and `read` on `aria:<id>`, since it reads
the transcript and form (without `read` the aria is not found); with `outfit` (or neither,
meaning `default`) on `outfit:<name>`, and the daemon dresses that outfit's
`[system.decide]`. An override of provider, model or api is also checked on
the daemon, whatever else the request names, so `decide:outfit:<name>`
decides in that outfit's model only and send on an aria does not pick its
model. Naming an aria and an outfit is refused.

**Troupes.** `join` on `troupe:<name>` is checked by `troupe.sign` and
`troupe.identity` themselves, and `admin` on it by `troupe.entries` (from a
caller), `troupe.leave`, `troupe.policy.set` and `troupe.apikey.mint`, since
the guard knows only figaros and the daemon. `troupe.apikey.revoke` and
`troupe.apikey.ls` decide for themselves too (below).

**The troupe layer.** A call the node's own policy refuses may still be
allowed by the troupe policy in force (below, under Troupe membership), but
only where the node's policy grants the principal `troupe:<name>` the same
verb on the same resource. That binding is what the node lends the troupe:
`troupe join --delegate all` binds it to an all-granting role, `none` binds
nothing. A denial caused by the missing loan says so. The troupe never
decides `use` on `sandbox:local` or `admin` on `troupe:<name>`, whatever it
or the loan says. No peercred uid, token client or edge service may resolve
to kind `troupe`. The troupe policy's `[[issuers]]` are added to the node's
own unless `[authz] troupe_issuers = false`: https only, `clients` resolve
only to `user` or `service`, never one of the node's own URLs or scopes, and
never trusted for the edge's reverify.

**Publishing one form.** An upstream endpoint seats only a caller the edge
names: a request with no `Remote-User` is refused. To make one form public,
the edge stamps every public request with a reserved identity (`Remote-User:
public`, which no account at the issuer may hold), the endpoint seats it as
`user:public@<issuer scope>`, and the node policy binds that principal to a
role holding `read` and `listen` on `aria:<id>`. Name the form by `aria:`,
not `role:@`: a role grant follows whatever aria the role targets, so a cast
would change what is public. The public user is an ordinary user, so every
`user:*` bind, and every group bind the edge's headers reach, covers it too:
on the public route the edge strips `Remote-Groups`, `Remote-Principal`,
`Remote-Client` and `Authorization`, and the operator keeps the name off
every real account. `read` includes `figaro.form.log` and every `form.delta`
carries before values, so a form readable to any principal is readable with
its whole history. The `anonymous` kind of 0.103.10 is refused at load
wherever a principal is named (a policy or troupe policy bind, a uid, the
owner, an issuer client or edge service), naming this replacement.

**What a caller is told.** Every answer is keyed on the resource and the
caller's grant on it, whoever the caller is. An aria it may not read, a
catalog (`@models`, `@reaped`, `@successions`) or a name included, answers
"not found". The computed forms `@arias`, `@topology` and `@recent`, with
`figaro.list` and `node.resolve`, answer with only the rows it may read, and
name a parent only when that row is readable too. `@troupe` names this node
and every peer, so it answers only a caller that may `read` (or `listen`, to
follow) the daemon or `troupe:<name>`. The methods that judge in their
handler (the troupe methods, `gc.undo`, `reaped restore`), and `move` over a
fork tree, judge on the troupe the call names or the nodes they would touch
before they say anything they looked up. A caller that may not read this
node's troupe is told only "this node is not in troupe X", and
`troupe.apikey.ls` echoes whatever troupe it named, ledger or static; an api
key it neither minted nor holds is one the troupe does not hold; `gc.undo`
restores only the groups whose nodes it may read; and no refusal names a
node it may not read. A refusal names the caller's roles, or the troupe that
would have lent the grant, only to a caller that may `read` the daemon;
anyone else reads `<principal> may not <verb> on <resource>`.

**Kind wildcards.** jkauthz matches `<kind>:*` on kind alone; the issuer
scope is part of the id, so `user:*` admits users from every issuer, troupe
issuer and api key. A troupe policy may not bind `user:*`, `service:*` or
`sandbox:*`; a node's own policy may, and each is logged at load. `node:*`
is allowed in both: node principals come only from mTLS peers and from a
node's own issuers. A version adopted from the ledger passes the same rules
as one set at an endpoint; one that breaks them (the root may sign anything)
grants nothing on the node and its issuers are not taken up. The real fix
is in jkauthz: a scoped wildcard (`user:*@auth.example.org`) that a troupe
policy could bind, after which the bare forms can be refused everywhere.

`x-caller` is **attribution only and never authorizes**. It lands in
`Identity.Label`, a different field from `FigaroID`, so an assertion naming
its own target cannot impersonate it. The stamped principal rides beside it
on every prompt block (`message.Content.Principal`), so a transcript says who
spoke as well as who claimed to.

A figaro may fork itself from inside its own running turn. The fork handler
calls `Backend.ForkWith` directly rather than queueing on the agent's inbox,
so nothing waits on the turn that issued it
(`TestFigaroCanForkItselfFromInsideItsOwnTurn`).

The reply is a **server-authoritative live-render stream**:

- `figaro.aria` (`MethodAriaFrame`): push one **`Page`**: the single wire
  shape, pulled by `figaro.read` and pushed here. A `Page` is
  `{parts []TurnPart, more, metrics?}`; a `TurnPart` embeds a `Turn`
  (`{turn, inquiry, at, lts, sealed, nodes, live}`) plus `from` /
  `clipped_head` / `clipped_tail`.
- `turn.done` `{reason,idle}`: the turn ended; `idle` says whether queued work
  remains. It is control state, not transcript content.

Node **addresses** are positional: inside a part node `i` is `(turn, from+i)`.
Current snapshot nodes may also serialize a legacy string `id` containing
fig-IR provenance or a provider tool-call receipt; that field is not UI
identity. `Live` is the open suffix: `live.from` is the boundary, and any
ordinal below it is committed and can never change again. `NodeDelta` keeps an
explicit positional `uint64 id` because a delta may reference nodes sparsely.

A pure delta push is a `Page` whose single part carries `live` and no snapshot
`nodes`. A `live` frame with no deltas closes the current streaming suffix, but
only `sealed:true` makes the whole turn final. Every part repeats its `inquiry`
so joining mid-stream does not depend on one opening frame. Push and pull use
one type and overlapping application is idempotent.

## Live-render node model: `internal/livedoc` + `internal/cli`

A live turn is an **append-only, ordinal-stable** `[]Node`. A `Node` is
`prose` | `thinking` | `tool` | `steering`; a tool carries
`Name`/`Args`/`Status` (`running|ok|error`)/`Output`. `internal/compose` builds
nodes from canonical IR. `aria.Server` compares the materialized suffix and
emits `NodeDelta{set,unset,patch}` frames; `aria.Client` folds them. The older
`livedoc.Op`/`DiffNodes` helpers are local utilities, not the current RPC
notification vocabulary. Presentation remains client-owned.

`internal/cli/livelog_bridge.go` connects the folded client model to two
renderers in `internal/livelog/render`:

- **Incipit** paints inline. Closed slices freeze to native terminal scrollback
  exactly once; only the open suffix remains repaintable. The inherent limit is
  that the terminal may push an over-tall live region into scrollback before
  Figaro can repaint it.
- **Transcript** is the opt-in alternate-screen pager over retained/fetched
  history. It continues applying live pages while the user scrolls and pages
  older ranges by `(turn,node)` anchors.

Presentation is a pure client concern. m shows more (other name spellings, node addresses);
Ctrl-T enters or leaves the transcript. Thinking is muted by default, tools are
native widgets, and spinners animate locally. The wire carries semantic node
data rather than terminal rows, ANSI, width, theme, or animation ticks.

## Provider layer: `internal/provider/anthropic`

Direct HTTP+SSE, no SDK. Translates IR <-> Anthropic wire and caches the
per-figaro wire bytes (`store.Log[[]json.RawMessage]`, keyed by figaro LT).

- **Cache the exact accumulated turn, never a lossy re-encode.** `Send`
  caches the sanitized provider-native assistant response, which preserves
  thinking-block **signatures** and `redacted_thinking` verbatim. Re-encoding
  from the IR would drop the signature (the IR has no home for it) and a
  replayed unsigned thinking block is a 400. The cache-miss fallback drops
  thinking blocks rather than emit unsigned ones.
- **A stream that closed cleanly is not yet a reply.** The drained message
  goes through `provider.CheckCompletion` before it lands. Two faults: no content blocks at
  all, whatever the stop reason; or a stop reason that is not a way of
  finishing. `provider.AnthropicStopReason` is the one table for the wire's
  words, and a word it does not know (`refusal`, `content_filter`, anything
  newer) is `StopError`, never `""`. On a fault the content the model did
  produce lands marked `error` and the send returns the fault, so the turn
  ends `error: <provider>: the provider refused the completion
  (stop_reason=refusal): ...` with the wire's word in it. Before this an
  upstream filter answering 200 with an empty body recorded a normal `stop`
  with no content, the figaro went quiet, and since the trigger stayed in
  history every later turn did the same (jack-work/figaro#24). The SSE
  drain no longer synthesises `end_turn` for a `message_stop` that arrived
  without one either; the empty string travels and decodes as the fault it is.
- **Extended thinking** (`anthropic.go::applyThinking`). Two model families:
  adaptive (Opus 4.6/4.7/4.8, Sonnet 4.6) take `{type:"adaptive"}` +
  `output_config:{effort}` and ignore a token budget; older models take
  `{type:"enabled", budget_tokens}`. Crucially, set `display:"summarized"` -
  the Claude-Code/OAuth default is `"omitted"` (signature only, empty thinking
  text). Knobs: `system.thinking_effort` (low|medium|high|xhigh|max; default
  high) and `system.thinking_budget`.
- **Automatic prompt caching** (`markCacheBreakpoints`)
: see cache-control.md.
- **Auth**: OAuth via hush; Claude-Code identity headers + beta
  flags. `anthropic-beta` does not need `interleaved-thinking` for adaptive
  models.

### Responses dialect: `internal/provider/responses`

Which provider and transport a model reaches is decided in
`internal/provider/routed`; see [providers.md](providers.md). The Responses
dialect sends the locally reconstructed conversation as one request per turn,
over a WebSocket or an HTTP SSE stream as the route chose. There is no remote
continuation dependency, `previous_response_id`, or durable server-side
session.

- `stream.go` forwards argument deltas immediately and correlates
  calls by call ID, announced item ID, then an **explicit** output index.
  Copilot may re-encrypt item IDs between events; an absent index must not
  accidentally match tool zero. Complete calls can execute while other output
  is still streaming, but partial JSON never executes.
- `response.incomplete` terminates the read without waiting for socket closure.
  `max_output_tokens` means length-limited output; filtering, unsolicited
  steering, failure and cancellation stop with an error instead of pretending
  to be a normal completion. Received text and completed calls survive failed
  reads. Completed native items retain opaque reasoning for local replay.
- Malformed completed arguments use `message.MalformedArgs`, the same refusal
  mechanism as other providers: no execution, an `INVALID_JSON` tool result,
  and the original bytes retained. The native cache also carries the quarantine
  envelope so the next request remains valid. A call already dispatched cannot
  change arguments later, and an authentication rejection is retried only
  before any assistant output has been observed. The WebSocket client exposes
  handshake status: a 401 refreshes once; a 403, 429 or other rejection does
  not invalidate credentials. Redirects are refused, and the per-message read
  budget is 32 MiB rather than the client library's 32 KiB default.
- `capabilities.go` validates published model-specific request constraints
  before credential resolution. Astra rejects sampling controls and supports
  `low`, `medium`, `high`, `xhigh`, `max` reasoning effort. Unknown model families
  remain unconstrained; settings are never silently discarded.
- `wirelog.BeginStream` makes both transports visible in `doctor provider`
  (method `WS` or `SSE`),
  including while in flight. It records timing, byte/event counts, argument
  deltas, unmatched deltas and terminal status, not headers, argument text,
  opaque identifiers or free-form provider errors. An unknown event increments
  a counter rather than growing a log of provider-controlled strings.

### Wire dumps: `system.environment.figaro_wire_dir`

Set on a figaro, it makes every provider (messages, chat, responses) write each
call as `<dir>/<figaro>/<ns>.req.http` and `.resp.http`: the request line,
headers and body, then the status, headers and the stream (one frame per line
for responses). Files are created `0600` in a directory held at `0700`.
Credentials are masked by name, in headers and query parameters alike: any
name containing `auth`, `key`, `token` or `secret`, and cookies.
`Authorization` keeps its scheme. The body is not masked. It is the whole
conversation, tool output included, so a secret that entered the context is
written in clear: a second copy outside the store, which nothing cleans up.
The key is owner-held.

### The provider binding is live, not a birthmark

`system.provider` is form state like any other key, and the bound form is
authoritative. The agent holds a `ProviderFactory` and re-resolves the binding
at the top of **every** provider round (`internal/figaro/provbind.go`,
`syncProvider`), after that round's queued `set`s are serviced: so
`figaro set system.provider copilot` (or a re-applied outfit that moves the
figaro) takes effect on the next round, with no restart and no fork. Before
this, the instance was frozen at create/restore: a figaro whose provider was
wedged (a persistent `overloaded_error`, say) could not be moved off it while
the angelus stayed up, and `figaro status` cheerfully reported the *old*
provider while the bound form said otherwise.

- The binding is `{name, knobs, instance}` published through an
  `atomic.Pointer`: written by the drain loop, read lock-free by
  status/metrics on RPC goroutines.
- **Model is not a rebuild trigger.** Every provider resolves `system.model`
  from the per-turn snapshot inside `Send`; rebuilding on a model change would
  only discard the in-memory wire projection. Build-time knobs
  (`system.reminder_renderer`, `system.max_tokens`)
  do trigger one.
- A factory error **fails the turn** naming the provider. Falling back to the
  old instance would silently contradict the bound form: the exact confusion the
  bug produced.
- Switching is safe because the IR is canonical and each provider owns its
  own translation channel: the new provider simply re-projects the history it
  has not seen. That makes the cache-miss encoder load-bearing: it must drop
  unsigned thinking blocks (both the SDK and raw Anthropic encoders do).

### Credentials belong to hush, not to a figaro: `internal/auth`

A provider instance is per-figaro, so anything cached on one is cached N
times. That is fine for a wire projection and wrong for a credential.

figaro holds no credential state at all. hush does, one agent per machine,
one copy of each secret, and it does both jobs a credential needs:

- **Refresh**, for an OAuth pair (anthropic): the agent renews before expiry
  and every reader sees the current access token.
- **Exchange**, for a credential an API will not take directly (copilot):
  the GitHub token is traded for a ~30-minute session token, which arrives
  with the API host to spend it at. hush's `copilot` grant performs it.

Both run on the same machinery, single-flight, persist-before-publish,
proactive renewal at 0.7 of the token's lifetime, backoff, encryption at
rest, and a permanent-vs-transient error taxonomy. figaro asks over a unix
socket on each resolve; **that round-trip is the sharing**. A cache in
figaro would reintroduce exactly what this replaced: the Copilot session
token used to be cached on the provider instance, so a fleet paid one
exchange per conversation, and the herd of retries earned a 403 that figaro
rendered as "No provider connected".

- `provider.Registration.ExchangeGrant` / `ExchangeURL` declare that a
  provider's bearer is minted rather than stored. `ExchangeURL` returning
  `""` means this installation does not exchange (Copilot's direct mode
  presents the GitHub token unchanged).
- For such a provider the credential chain is **only** the hush strategy
  (`internal/boot/resolver.go`). The env var and the stored `api_key` are the
  DURABLE secret, not a bearer; presenting either would present the wrong
  credential. They are handed to hush once by
  `ensureExchangeCredential`, which is also the migration path off
  `providers/copilot.toml`, and never read again.
- Routing travels with the token: hush returns `api_base` metadata,
  `auth.OAuth` publishes it, and `auth.Endpoint` walks an `Aggregate` to
  find it.
- **The agent outlives the binary that spawned it.** figaro's hush is
  embedded, figaro re-execs itself as the agent, so a new figaro can be
  talking to an agent from the previous release, which answers a grant
  registration with "client_id is required". `ensureExchangeCredential`
  calls hush's `managed.Hush.EnsureGrant`, which asks the agent what grants
  it supports (`Client.SupportsGrant`) and, when figaro owns it, restarts its
  own child. An external agent is the user's,
  so figaro says what is wrong instead of killing it.
- **A failed mint is not a missing credential.** `authFailureHint`
  (`internal/cli/provider.go`) keeps them apart: no credential at all gets
  the connect-a-provider menu; a failed exchange keeps the provider's own
  status code and says to retry.

## Tools: bash & backgrounding

The bash tool (`internal/tool/bash.go`, run by `internal/sandbox/local/exec.go`) runs each command via
`bash -c` in its **own process group** (`Setpgid`). It waits up to `yieldMs`
(default 10s); if the command is still running it **auto-backgrounds as a
tracked session** (not killed): follow up with the **`process`** tool. Args:
`background:true` (background immediately), `timeout` (hard-kill deadline,
default 30m), `pty`, `yieldMs`. `killTree` SIGKILLs the whole group
only on **timeout or cancel**, never on normal completion.

Completion is the foreground exit plus at most **3 s** (`waitDelay`) for the
stdout/stderr pipe to drain, and that has consequences for `&`:

- A bare `cmd &` child **inherits** the stdout/stderr pipe, so the call
  returns about 3 s after the shell exits, with the pipe closed under the
  child. The child keeps running, but whatever it writes after that is
  **lost**, and it is not a session the `process` tool can see. Use
  `background:true`, `cmd & wait`, or serial commands. (An agent that fires
  parallel `git clone … &` and immediately `ls` will see incomplete results.)
- A **redirected** `cmd >/dev/null 2>&1 &` releases the pipe, so the call
  returns immediately and that child **orphans**: it keeps running to
  completion but is untracked: no captured output, no supervision, invisible
  to the `process` tool. Fine for true fire-and-forget (e.g. a quick
  `figaro set … &`); don't rely on it for work you need to observe.

Rule of thumb: don't background with bare `&` and assume completion. Use
`background:true` + the `process` tool, `& wait`, or serial commands.

Sessions live on the **daemon** (`Angelus.Sessions`), not on the agent, keyed by
figaro id as scope: so a backgrounded job survives its agent being reclaimed and
keeps its id across a wake. `figaro kill` reaps a figaro's sessions; hibernation
does not.

### Boxes: `internal/sandbox/box`

A box is a unit (an nspawn container, a VM) the daemon reaches only over a
unix socket. `figaro box serve` runs inside it and serves `api/sandbox` from
the `local` provider over jkrpc: `box.open` (scope = figaro id, workspace,
env), `box.exec` and `box.session.*` with output as `box.chunk` and
`box.exit` notifications keyed by a handle the caller picks, and
`box.fs.*`, where an update is a compare-and-swap on the old bytes'
sha256. It reads no config and writes no state.

```toml
[sandbox.boxes.judge]
exec    = "/run/figaro/boxes/judge/exec.sock"   # box serve --socket
endpoint    = "/run/figaro/boxes/judge/endpoint.sock"   # optional: the box's way back
profile = "build"                                # carried, not yet read
```

`system.sandbox = "judge"` opens it. The box owns the directory its exec
socket lives in, so the daemon opens `exec` with openat2 refusing a link
in any component (`O_PATH|O_NOFOLLOW` on the last one where openat2 is
missing), refuses anything but a socket, and connects through
`/proc/self/fd`: a link there cannot point it at another socket. So a
configured `exec` path must contain no symlink at all, a legitimate one
included (`/var/run/...` is refused; write `/run/...`). Paths are paths in the box: a box
figaro is born without the CLI's host cwd, `system.cwd` (if dressed)
resolves against the box's `--workspace`, and none of it needs `use` on
`sandbox:local`. Cancelling an exec or killing a session signals its
process group in the box. When the socket drops, everything started over
it ends with exit -1 and a line saying so; the next call redials, and
sessions are found again. A dropped connection kills its execs in the box,
not its sessions; `figaro kill` kills those. Isolation is what the box
server claims, `local`'s, named `box`: the server cannot vouch for the unit.

The daemon listens on each `endpoint` (0660) at start; `box serve --endpoint
<path>` gives every command `FIGARO_TROUPE=unix://<path>` and
`FIGARO_RUNTIME_DIR`, so `figaro` in the box calls back as the box and
never starts a daemon there.

Figaro holds no grants to files: which paths a figaro sees is the box's own
business, decided by whatever answers on the `exec` socket. The first line of
each connection is `box.open`, a JSON-RPC request with the figaro's id as
`params.scope`. The valet is such a box, a project of its own: it runs the
tools as you in a namespace that holds only the paths you granted that figaro.
(`valet grant`, `valet grants`, `valet revoke`; `figaro valet` is gone.) Who
may `use` a box stays figaro's policy.

**A box named `local`** is where a figaro runs that names no sandbox, or
`local`. A daemon under a user of its own cannot be "this machine as me", so
the owner's user serves it: `figaro box serve` as a unit of his user manager,
with `Delegate=yes`, on a socket the daemon's user may open.

```toml
[sandbox.boxes.local]
exec = "/run/figaro-valet/exec.sock"
```

Nothing is written on any form for it, so a daemon that runs as the owner
again needs no undo. Unlike in another box, `system.cwd` is a directory of the
host and stays; the daemon takes it unseen, since it may not look into his
home, and one the box does not find falls back to `--workspace`. It takes no
`endpoint`, `host_endpoint` or `children`: its tools call the daemon at the
owner's socket and count as their figaro there (`peer-check.md`). A session
in the background there outlives a restart of the daemon, not of the box.
Under a systemd socket unit `box serve` takes the socket it is handed, so
calls wait while it restarts, and `--tools-memory-high 22G` slows its tools
together at that size, not the server.

`[sandbox] local_tools = false` takes `local` away, unless a box has the name: a figaro whose
`system.sandbox` is `local` or unset is refused when it opens (at birth, or
when it wakes) with the way out, naming a box. House and estate mode set it,
since a tool run as the daemon's uid can rewrite any figaro's store. Setting
`system.sandbox` on a refused figaro does not open it, so that is how one is
moved. `[sandbox] default = "<box>"` names the box a figaro born naming no
sandbox runs in: the birth (new, fork, bind, import) writes it on the form,
so a house mints into the owner's box without every outfit saying so. A
figaro that names `local` is not moved.

### Removed: bwrap

`system.sandbox = "bwrap"` named a bubblewrap provider on the daemon's
host. It is gone: such a figaro refuses to open its sandbox until
`system.sandbox` is `local` or a box. Under `local` an unusable
`system.cwd` falls back to the daemon's cwd.

### Troupe keys

**Federation status: in development.** Solid: troupe keys, membership (join, leave, revoke,
gossip) and the cross-node listing (`ls`, the pager's `L`). Not yet settled:
moves across nodes, what one node answers about a figaro held on another
(moving, moved, owner down), and troupe policy v2 (binding principals other
than the owner).

`[troupe] name` turns them on. The root is an Ed25519 key held outside every
node. Every command that takes it reads it on stdin and never writes it; it
lives in hush as the secret of a `troupe-root` command whose script pipes it
into `figaro troupe "$@"`, so `hush troupe-root create <name>` derives the
root certificate from it (the same bytes on any machine) and issues this
node's intermediate, a CA for one year that may sign only leaves under
`spiffe://<name>/`. `hush troupe-root intermediate <name>` renews it, or issues
one on another node from the same root. The CLI signs; the root never
reaches the daemon or the disk. Under `<state>/troupe/<name>/` sit
`root.crt` and the intermediate and node keys and certificates, 0600.

So that the root stays with the founder, `hush troupe-root intermediate
<name> --for <node id> --out <dir>` issues another node's intermediate instead:
`root.crt`, `intermediate.crt` and `intermediate.key`, 0600, into `<dir>`,
which must be a tmpfs unless `--allow-disk`; it prints the fingerprints
(root, intermediate, public key) and nothing secret, and never overwrites.
On a node where the key should not rest on disk, `[troupe]
intermediate_key_credential = "<id>"` reads it from
`$CREDENTIALS_DIRECTORY/<id>` (systemd `LoadCredential=`) and never from
the troupe dir, while `root.crt` and `intermediate.crt` stay there. A
missing credential, or one that is not the key the certificate names, is an
error that closes the node endpoint; a key still at rest beside it is logged.

A node can hold no intermediate and keep even its node key off the disk.
`figaro troupe keygen --out <tmpfs dir>` makes the key there and prints its
public key; it is delivered as a credential and named by `[troupe]
node_key_credential`. On a node that holds an intermediate, `hush troupe-root
leaf <name> --for <node id> --public-key <hex> --endpoint
<host:port> --out <dir>` issues that node a leaf for the key, signs its join
(owner: the caller), has the root name this node its renewer, has the
daemon spread both, and writes `root.crt`, `node.crt` and `joined.json` for
the node's troupe dir: all public, and the private key never travels. The
node renews from its renewer for the same key and writes back only
`node.crt`; a new key means a new credential and a new `troupe leaf`.

The daemon issues its node certificate (URI SAN
`spiffe://<name>/node/<node id>`) from the intermediate at start and renews
it, with a fresh key, once less than a third of its life is left (checked
hourly). Its life is `[troupe] leaf_ttl` (default `7d`, one day to ten
years), never past the issuer's `[troupe] max_leaf_ttl` (default `30d`) or
the intermediate's end; a leaf-only node sends its `leaf_ttl` to its
renewer, which grants the same way, and a 30-day leaf renews from day 20.
A longer leaf trades revocation lag for fewer renewals: it matters only for
a stolen node key nobody revokes, since a revoked node or intermediate is
refused whatever its leaf says; the node endpoint and the dialer take each new one on the next
handshake. With `[troupe] name` set, `[endpoint.tls]` and `[peers.<id>]` may
omit their certificate files and the peer `identity`. An expired or missing
intermediate keeps local callers served, closes the node endpoint and the
dialer, and logs the command to run; `troupe ls` shows both expiries.

### Troupe membership

`[troupe] provider = "static"` (the default) takes the members from
`[peers]`. `provider = "figaro"` takes them from signed entries instead, and
`[peers]` must be empty: a join (signed by the admitting node's
intermediate, naming the node's endpoint and its owner, the principal that
joined it), a leave (signed by the node's own key) or a revoke (signed by
the root). Each is verified at the time it was signed. A leave or revoke
beats every join of its node, and a root revoke also voids the joins its
node's intermediates signed. A node holding an intermediate signs its own
join at start with `[endpoint.tls] advertise` (default `listen`; required when
`listen` is a wildcard), which marks it as able to sign others in.

The entries live in an unbound form the daemon writes (its id in
`<state>/troupe/<name>/ledger.form`); the signatures, not the form, are what
protect them. Nodes trade the whole set over `troupe.entries` on the node
endpoint: on a handshake whose digest differs, when a member first appears, and
hourly. Both TLS verifiers refuse a node outside the set and a chain through
a revoked node's intermediate; a revoke that arrives while links are open
closes them.

A node's certificate counts only when its node's own intermediate issued it,
or a **renewer** the ledger names for that node: a renewer entry, signed by
the root (`hush troupe-root renewer <name> <node> <renewer>`)
or by the node's own intermediate. Both TLS verifiers apply this, and so do
a leave (a leave under a leaf from any other intermediate does not count)
and the old-key proof of a rejoin, and so does a join: once a node has a
join from its own intermediate or a renewer, a join from any other
intermediate no longer sets its endpoint, owner or admitter. So an intermediate
cannot act as, or move, a member that is not its own or its renewee. A node joined through another member
holds a leaf from that member, which the rest of the troupe takes once the
root names the member its renewer; `troupe join` says so. A revoked
renewer renews nothing. The joiner cannot name its renewer itself: the key
it would sign with is certified by the intermediate it would name, so a
rogue intermediate could forge the same statement for any member. That
needs node ids bound to a long-term node key, which UUID ids are not.

`troupe.sign` admits a node: a caller holding `join` on `troupe:<name>`
sends a node id, an Ed25519 public key and an endpoint, and a node holding an
intermediate returns a leaf (the `ttl_ms` asked, seven days if none, at
least a day, under its `max_leaf_ttl`; an ask past that is granted the most
and logged at Warn once a day per node, and `ttl_ms` in the reply says what
was granted, which `troupe join` reports), its issuer, the root and the
entries, which now carry the new join. A node holding only a leaf refuses
and names the members that can sign. A node id that is already a member is
signed again only when the request is signed by that node's old key (its
leaf may have expired), so holding `join` does not let anyone act as an
existing node. A joined node renews its leaf the same
way over the node endpoint, as a node principal asking only for itself and only
of its renewers, which needs its current leaf, unexpired and unrevoked; a
member that is not its renewer refuses. A renewal from a new endpoint signs a
join carrying the owner from the node's vouched joins (its own
intermediate's or a renewer's), and is refused when it has none, so a
renewer never repeats an owner another intermediate wrote. Once the leaf
expires the node joins again. `troupe.identity` (also `join`) returns the caller's principal,
the root and its SHA-256, and the signers, for a joiner to check before it
trusts anything.

A join's owner is the caller's principal as `troupe.sign` saw it, so
since issuer scoping it reads `user:alice@auth.example.org`. Joins signed
before that name their owner unscoped; such ledgers exist only in
development roots, and nothing rewrites them.

**The troupe policy** is a ledger entry too: a version, the admin who asked
(`by`), and the document (policy TOML plus optional `[[issuers]]` and
`setters = ["<node id>", ...]`), signed by the root or by a node's
intermediate. Versions are adopted in order: one the root signs always
counts, and the root signs version 1 (`hush troupe-root policy set
<name> <file> --root`); any later version counts only if its signer is a
setter of the version adopted before it. So an intermediate the policy does
not name cannot publish, and a setter dropped from the list cannot return
by writing a higher version. A ledger stores a node's policies only once
some stored version names it, and keeps every version, so each can be
checked against the one before. `troupe.policy.set` checks the document,
refuses explicit grants on `sandbox:local` and admin or every verb on the
troupe, refuses on a node that is not a setter of the version in force,
signs the next version, and spreads it before it returns. Among the
versions that count, the highest version is in force on every node; within
one version the root's entry beats any setter's, and the highest body hash
breaks a tie among the rest; a write that lost a tie and a version that did not count stay
visible to `troupe policy show`. A root revoke of a signer voids its
versions, so the chain continues without them. Passages, answers and `troupe.entries`
replies carry each side's policy version, which `troupe policy show` lists
per member with the age of the sighting. With `provider = "static"`,
`[troupe] policy` names an unsigned file instead, read at start and on a
policy reload. `troupe ls` marks a member quiet after two hours unheard
and lapsed once unheard longer than the life of the leaf it last presented
(either side of a handshake records it), or this node's `max_leaf_ttl` when
none was seen.

`troupe.leave` (admin on the troupe) has the daemon sign its own leave with its node key;
a root revoke reaches the daemon through `troupe.entries` from a caller
holding admin on the troupe. Either is spread to every member before the
call returns, which says who heard. A member that already holds the leave,
having learned it by gossip, lets the leaving node through the handshake
only to answer that it holds the leave (no ledger version, no call), and
the leaving node counts it as heard. An endpoint gives an evicted node's open
connections a second to finish the reply in flight, then closes them.

### Troupe api keys

An api key is a credential the troupe issues, for a principal of its own:
`service:<name>@troupe:<troupe>` or `user:<name>@troupe:<troupe>`. The scope
cannot be an issuer's (`troupe:<name>` does not parse as a URL host), so a key
never passes for an issuer's principal, and it carries no groups. Grants come
from policy naming the principal, like any other.

The wire form is `fgk_<id>_<secret>_<crc>`: a 10-character id, 32 random
bytes, and a CRC32 that catches a typo before any lookup. All base32. A node
keeps `sha256("figaro-api-key\0" || id || secret)` and never the key; with a
256-bit secret a slow hash would cost every connection and buy nothing.
`figaro troupe apikey mint` makes the key in the CLI and sends only the id
and the hash, so the key reaches a node only when it is presented.

`troupe.apikey.mint` takes admin on the troupe. A node holding an
intermediate signs an `apikey` ledger entry: the id, the principal, the hash,
`not_after` (required, at most 365 days, 90 by default), the nodes the key is
good on, the admin who asked (`by`) and the signing node. A leaf-only node
refuses and names the signers. The nodes are a sorted list of node ids, or
`*` for all of them; the minting node alone unless `--nodes` names others.
Mint refuses `*` while any member is leaf-only, naming those members, so a
key reaches a leaf-only box only when its minter names it.
A key counts only when the root signs it or its signer is a setter in the
policy version in force, the rule policy versions follow: troupe policy
grants a key's principal by name, so a key from any other intermediate would
carry those grants. A node that is not a setter refuses to mint, and a key
whose signer stops being a setter stops counting.
`troupe.apikey.revoke` is open to the minter, the key's own principal (a
leaked key can revoke itself) or a troupe admin. The serving node signs an
`apikey-revoke` with its leaf, and any member's leaf will do: a rogue
member can revoke keys, which denies service and grants nothing. A revoke beats its key in any order, and a root
revoke of the signer voids the keys it signed, as does a second entry under
the same id. Both are spread before the call returns and logged as
structured events (id, principal, by, node). `troupe.apikey.ls` lists every
key to a troupe admin, and otherwise the keys the caller minted or that name
it; it also says who the caller is, which `troupe login` uses. Key entries
have a cap of their own (1024 of each kind), apart from the joins. An expired
key and its revoke leave the ledger a day after neither can matter, and
gossip cannot bring them back.

`authz.APIKeys` holds the live set behind an atomic pointer.
- Opening a key: parse, look up by id, constant-time compare of the hash,
  then `void`, expiry, and that this node is among the key's nodes.
- Unknown id, wrong secret and junk all fail with the same error.
- Every RPC re-reads the key from the current set, so an expired or revoked
  key stops at the next call.
- A node never forwards a key's call to a node outside its audience
  (`authz.ForwardableTo`, checked where a peer link opens), and a node endpoint
  refuses a forwarded key that does not name it. A key never reaches a node
  it was not minted for.
- A revoke cancels every connection the key holds, forwarded ones on other
  nodes included, as each node takes the revoke. Each connection also ends at
  `not_after`.
- `[[authz.api_keys]]` (id, principal, sha256, not_after, and optionally
  nodes, default this node) adds keys from local config for that node alone,
  outranking a ledger entry under the same id. `troupe apikey mint --static`
  prints the key and the stanza.

How fast a revoke lands. The serving node refuses the key at once, and
spreads the revoke to every member it reaches before the call returns; the
reply names any it missed. A member unreachable then still admits the key
until it hears, at its next exchange with any member: a handshake whose
ledger digest differs, or the hourly gossip round. The bound is the gossip
interval, one hour, after the member is reachable again; a key's `not_after`
bounds a member that never returns. Keep everyday keys short (days or weeks)
for this reason, well under the 365-day ceiling.

A troupe file with `[auth] scheme = "api-key"` sends the key as the bearer,
over wss only. It comes from `key_file`, which must be 0600 or tighter and
owned by the caller, or from `$FIGARO_STATE_DIR/troupe/<name>/api.key`, sealed by hush, which
`troupe login` writes after the endpoint accepts the key. Keys are taken on
`authn = "bearer"` web endpoints and on the node endpoint. An upstream endpoint does not
take them yet: the edge would have to pass them through.

The web endpoint listens on a unix socket, so it cannot see a caller's source,
and failed presentations are not rate-limited there. Guessing a 256-bit
secret is out of reach; a limit for hygiene belongs at the edge.

## Storage

State root `~/.local/state/figaro/arias/`: parallel XWAL trees in `ir/`,
`form/`, and `translations/<provider>/`, plus `_meta/<id>.json`
for list/status metadata. See store.md for reading these safely.

`XwalBackend` memoizes one row cache per (figaro, channel) so a reader sees the
writer's appends lock-free. Those caches are bounded and evictable; what they
cost and when they are released is [reclamation.md](../contributing/reclamation.md).
