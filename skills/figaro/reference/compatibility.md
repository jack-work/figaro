# Compatibility between a CLI and a daemon of another build

A CLI and a daemon do not have to be the same build. What decides whether
they can talk is what the daemon reports on `status` (local socket) and
`hello` (node endpoint): its build, its release, its protocol, and a list of
capabilities.

## The contract

- **Protocol.** `rpc.ProtocolVersion` changes only when the wire breaks: a
  method renamed or removed, a field that changes type or meaning, a frame
  an older side cannot read. A different protocol is refused. One
  exception, by Gluck's order for 0.104.0 alone: see "The 0.104.0 overlap".
- **Versioning.** A minor release (0.52 to 0.53) only for a break of
  wire, store, config or CLI; everything else is a patch (0.52.4 to
  0.52.5), new methods and optional fields included, as 0.56.1's
  `except_nodes` and 0.56.2's `peers_unasked` on a listing were. A wire
  break is also a `ProtocolVersion` bump (see "Adding something to the
  wire"). `scripts/release.sh` records the wire golden at every cut and
  refuses a patch when `ProtocolVersion` moved since the last release.
- **Store.** A store break is a generation (`storeVersion`) or channel
  schema (`channelSchemas`) change, or a new channel: an older build
  refuses or misreads the store a newer one wrote. `scripts/release.sh`
  records the store golden (`internal/store/testdata/store_shape/release.json`:
  generation, channel versions, one-shot repairs) at every cut, beside the
  wire golden, and refuses a patch over a store break. A repair alone
  writes a shape every build reads, so it is a patch. The two goldens are
  independent: a store break leaves `ProtocolVersion` alone. `version -j`
  and `angelus.status` carry the same fingerprint as `store`, so a deploy
  can compare a binary or a running daemon against the golden.
- **Anything an older side would get wrong without saying so** is a
  capability. The daemon lists it; the CLI refuses the feature by name
  against a daemon that does not. `qua.images` is the first: a daemon
  without it would run the prompt and drop the images. `form.seq` is the
  second: a daemon without it would drop a replica's client and sequence
  number, so a resent edit could apply twice; against it the form pit
  opens read-only.
- **Additive responses.** `form.access` and `form.view` mark a daemon whose
  form reads carry `access` (what this caller may write, from the write
  guard's own rules) and `view` (a table hint for a list in the form). An
  older daemon sends neither and the pit behaves as before: editable per
  form, every list nested. Neither is trusted: the daemon still refuses
  every write it would refuse without them.
- **Restoring a reaped figaro** is `figaro.reaped.restore`, a 0.54 method. It
  needs the `set` verb (not `kill`) on every node of the reaped group, and a
  troupe policy that grants `set` grants it. A set refused partway leaves the
  nodes before it restored, and the error names them.
- **@arias rows dropped `promoted` and `history_parent`** after 0.54.3,
  which shipped them. A row now carries `parent` (its history parent's id),
  and `@topology` holds the overrides: one key per figaro drawn away from its
  history, valued with the figaro it is drawn under. `@arias`'s view hint
  names `@topology` as its `overlay`; a pit from before ignores the hint and
  draws `@arias` with no override marks, and a newer pit against a 0.54.3
  daemon gets no overlay and draws that daemon's two keys as plain values.
  Writing `@topology` (a `set` on it)
  needs `set` on each figaro moved and `read` on each figaro it is drawn under.
- **`@arias-global`** is a caller-computed, read-only form with the same
  view as `@arias`, including the null and outfit anchors visible through
  that caller's global listing. Pager `:ls -g` mounts it and reports
  `ls -g requires @arias-global` if the daemon lacks it. Other list scopes
  keep using `@arias`; no request fields or disk formats change.
- **Caller-computed forms carry an `incarnation`** (`@arias`,
  `@arias-global`, `@topology`, `@recent`). The daemon renders the list
  once; every caller who may read every row is served that one list, whose
  incarnation is the daemon's epoch: minted at start and again on a policy
  reload. Its versions step once per change and never restart while the
  daemon runs, so `{incarnation, version}` resumes across opens, idle gaps
  and reconnects. A caller who may read only some rows gets a list filtered
  for it, with an incarnation of its own, minted when that list is first
  built and kept ten minutes after its last use (thirty seconds for a
  figaro's). `figaro.form` takes `incarnation` beside `since`: a read
  answers a delta only when the two name the list it would answer from, and
  anything else (another incarnation, or none) gets the whole snapshot. An
  older client sends no incarnation and so always gets a snapshot. A newer
  client reads incarnation 0 from an older daemon and never resumes from it,
  and a delta that comes back naming no incarnation is thrown away for a
  whole read. Incarnations of different lists are not ordered: a whole
  snapshot always replaces the cached one. The pager keeps the last list it
  saw, per daemon and per figaro, in the cache directory (`forms/` under
  `FIGARO_CACHE_DIR`), paints it at once on open and then resumes from it;
  deleting the directory costs one whole read.
- **`figaro.normalize` changed shape in 0.56.** The request takes
  `dry_run` (`segments` is gone); the response lists `detached` figaros and
  `dropped` overrides (`id`, `handle`, `under`, `reason`) instead of a
  `detached` count. The daemon reports `normalize.report`; a CLI refuses to
  normalize through one that does not, since an older daemon would drop
  `dry_run` and do the real thing. `figaro normalize` became `figaro
  doctor normalize`, with the old name kept hidden for one minor.
- **`figaro place` needs the `place` capability.** `figaro.place` draws a
  figaro under another parent through the hierarchy guard. A CLI refuses
  `place` against a daemon that does not report `place`, which would answer
  with an unknown method.
- **`figaro succeed` needs the `seat` capability** (0.74.5). Succeed seats
  its successor through `figaro.seat`, which a daemon before 0.74.5 lacks.
  A CLI checks for `seat` before it forks or casts anything, so against an
  older daemon succeed fails with nothing done; restart the daemon on the
  new build first. If a seat stops after a fork and nothing was seated, the
  recovery names `figaro kill <fork>`.
  A seat lands whole or moves nothing, and a successor it seats
  may take its predecessor's roles even when it is not the predecessor's
  fork. A 0.75.0 daemon refuses a figaro's seat of a non-fork, with nothing
  moved.
- **`figaro gc` plans before it acts.** It calls `figaro.gc.plan`,
  `figaro.gc.apply` and `figaro.gc.undo`, methods a daemon before them
  lacks; against one the verb fails with an unknown method and changes
  nothing. `figaro.gc` stays for an older CLI: it still collects childless
  outfit versions with no plan, and still runs the form-history pass.
- **`figaro.list` takes `except_nodes`** (0.56.1): nodes whose rows the
  caller already has, so the serving node does not ask them. It only
  narrows that node's fan-out to its peers; its own rows, and any node not
  named exactly by full id, are listed as before. `ls` through a troupe endpoint
  names its local node there and adds the local daemon's rows itself; a
  node the endpoint could not reach is reported as the endpoint saw it, and the
  local daemon does not try it. An
  older daemon ignores the field and still asks the caller's node; the CLI
  then drops whatever that daemon says about its node, refusal included,
  in favour of its own daemon's answer. An older CLI sends nothing and
  gets today's listing.
- **A listing with no bearer asks no peer** (0.56.2): a peer would refuse
  the call anyway, so the owner's own ls lists this node only, where it
  once warned once per peer. The response's `peers_unasked` counts the
  peers it left out, and `ls` says so in one line. An older daemon still
  tries and the CLI prints its warnings as before; an older CLI ignores
  the count.
- **`figaro.scopes`** (0.64) is the new name of `figaro.grants`, which
  still answers the same; each chain level carries its set under both
  `scopes` and `grants`. `figaro scopes` calls `figaro.grants` so it works
  against an older daemon, and reads either field.
- **`system.grants` is an object of owner grants**, no longer the old name
  of `system.scopes`. A CLI from before the change drops `system.grants`
  whenever it sets `system.scopes`. The daemon drops that removal from a
  `figaro.set` that also writes `system.scopes` while the board's
  `system.grants` is an object, so the outfit grants survive and a
  figaro's scopes write is not refused as an owner-held removal.
- **Folding rules.** The CLI folds form deltas with `api/form`. A change to
  how a patch folds (as in 0.52.1 and 0.52.2) bumps `FormDeltaSchema`, so
  an older mirror stops and refetches instead of folding wrongly.

## What the CLI does

| Daemon reports | CLI |
|---|---|
| the same build | accepts |
| the same protocol, the same minor release | accepts |
| the same protocol, another minor | accepts, warns once |
| another protocol | refuses with one message naming both builds and the restart command (`systemctl --user restart figaro.service`) |
| no protocol (0.52.3 and older) | the old rule: refuses any other build of the same scheme |
| a dev build on either side (no release) | the old rule |

A missing capability refuses only the feature that needs it, with the
capability's name in the error.

## Adding something to the wire

1. Additive and safe to ignore: add it. Old peers decode and ignore it.
2. Additive but wrong when ignored: add a `Capability` in `api/rpc`, list
   it in the daemon's `daemonCapabilities`, and have the CLI call
   `needCapability` before it sends the feature.
3. Anything else, including any rename, removal or type or encoding change
   of a wire field: bump `ProtocolVersion`, in a minor release. There are no
   compat shims. `api/rpc/testdata/wire_shape/release.json` is the wire shape
   of the last release (each exported `api/rpc` struct's JSON names, Go
   kinds and tag options, the types with a custom marshaller, and the
   exported string constants), with the version and protocol it was recorded
   at. `TestTheWireKeepsTheLastReleasesShape` fails when the tree loses or
   changes anything in it while `ProtocolVersion` still equals the golden's
   protocol; additions pass. Nothing in a lane regenerates the golden: the
   release records it, and the cut refuses a golden that differs from the
   one its version's tag shipped (for a tag without one, from the shape
   scanned from that tag's `api/rpc`), a version with no tag, or no golden.

### The 0.104.0 overlap

0.104.0 (protocol 2, the endpoint rename) also serves protocol 1, so its
nodes and clients need no lockstep window. Gluck approved this for 0.104.0
only (`comms.decisions.protocol-overlap`); it is not the rule, and any
other overlap needs his order. Every 0.104 client says hello 2 first, so a
connection that never does is a 0.103 client; a hello is answered in its
version and only the first one counts; status reports the connection's
protocol and lists the ones served; a node's passage names its protocol
(none is 0.103). A protocol 1 connection hears the old lapse name and the
address under the old key; both keys are read from anyone. Every
difference is one function in `api/rpc/protocol1.go`.
`TestThePreviousProtocolsNamesLiveInOneFile` refuses a name that file lists
spelled anywhere else in `api/rpc`. `TestProtocol1IsGoneByItsDeadline`
fails once the source is dated after `Protocol1RemovedBy` (2027-01-15)
while the file exists: it dates the source by `SOURCE_DATE_EPOCH` (the
flake's checks set the commit time; stdenv's 1980 default counts as unset),
else the HEAD commit, else the clock, so a rebuild of the v0.104.0 tag
later still passes. 0.105.0 deletes the file and its seams.

`troupe.sign`'s `ttl_ms` (0.54) is case 1, both ways: a renewer from before
it ignores the request's field and grants seven days, which the asking node
keeps and renews at a third of its life; the reply's `ttl_ms` (the life
granted) is absent from an older member, and `troupe join` then says
nothing about it.

The audit behind this contract: `git diff` of `api/` and `sdk/` across
every tag since v0.51.0 found only additive changes, apart from images and
the two fold-rule fixes.

## Tapes

A tape (`listen --record`, `figaro replay`) is format 1: a header line, then
frames. The header may carry an optional `model`: the provider, name,
effective context window and max output the recording saw. A replay with it
draws that window and never asks the replaying host's `@models`; a tape
without it (older recordings) falls back to the live catalog, as before. An
older replay ignores the field. Additive, so the format stays 1.
