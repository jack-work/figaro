# Reading figaros

A **figaro** is one conversation. Its id is a **figwal trunk id**: stable
across forks (the continuation keeps it). The whole figaro forest is backed by
**figwal** (a segmented WAL with native forking), not per-figaro directories.
See [trunks.md](trunks.md) for the fork/trunk/attend model; this file is just
about *reading* a figaro's contents off disk.

Two ways to read one: pick deliberately:

1. **The `figaro` CLI**: routes through the angelus's shared LogCache. Safe
   even while the figaro is being written to live. Use for anything mid-flight.
2. **Direct JSONL reads**: `cat`/`jq`/`rg` against the segment files. Use for
   offline batch work across many dormant figaros.

When in doubt, prefer the CLI: direct reads understand neither forks (a
trunk's history is spread across its node chain, with shared prefixes pulled
from parent dirs) nor the form watermark fold.

## Disk layout

The store root is `~/.local/state/figaro/arias/`. It is one figwal *trunk
store*, **not** a directory per figaro. The figaro id IS the trunk id; a trunk is
a root-to-leaf path through a fork forest of nodes, so a figaro's bytes are
spread across the node dirs along its path.

```
~/.local/state/figaro/arias/
├── xwal.json                  channel manifest (main=ir, codec=jsonl, reducers)
├── ir/                        the MAIN channel = the fork-node tree (the IR log)
│   ├── <NNN>.jsonl            root node's IR segments (figwal NDJSON)
│   ├── <outfit>@<hash>/      markerless outfit version
│   ├── n0/                    a fork child: .fork (base index) + its own segments
│   │   ├── .fork
│   │   ├── .trunk
│   │   └── <NNN>.jsonl
│   └── n1/ …                  sibling branches; nest n0/n1/… arbitrarily deep
├── form/                reducible channel (jsonmerge): same node tree,
│   └── n0/ …                  patches on a per-segment watermark base
├── translations-v2/<provider>/ wire cache per provider: same node tree, FK'd
│   └── n0/ …                  to the IR by mainLT (preserves thinking sigs)
├── _meta/<id>.json            list/status metadata (msg count, tokens, last-active)
├── schema.json                per-channel format versions (`figaro doctor schema`)
├── policy.json                written by the xwal layer, not by figaro; empty in
│                              practice, so nothing here reads it
└── .lock                      figwal's writer flock (one open store)
```

Beside it, `~/.local/state/figaro/.daemon.lock` is the store's lock: the
angelus and every offline opener hold it from before the first migration, and
it records the holder's pid and role (`angelus`, `doctor gc`, ...).

A live store also carries **dead channels**: `turn-wal/` (superseded by drain
plus tail repair), `_live/` (a retired transcript pivot, never a manifest
entry), and the legacy `translations/` tree that `translations-v2/` replaced.
Nothing reads or writes them. `internal/cli/doctor.go` names them:

```go
var deadChannels = []string{"turn-wal", "_live"}
// plus: any channel whose name starts with "translations/"
```

**Read `translations-v2/<provider>/`, never `translations/`.** The live channel
is built by `transChannel` in `internal/store/xwal_backend.go`:

```go
func transChannel(provider string) string { return "translations-v2/" + provider }
```

Key points:

- **Per-channel trees, not per-figaro dirs.** `ir/`, `form/`, and
  `translations-v2/<provider>/` each mirror the same node tree (`n0/n1/…` with a
  `.fork` marker carrying the fork base index). A fork forks all channels as a
  unit. Node ids (`n<N>`) are pure plumbing: never address them; address the
  trunk (= figaro) id, which lives in the `.trunk` marker in the `ir/` tree.
- **The IR is truth.** `translations-v2/*` is a derivable wire cache; the
  form is reducible (a watermark + jsonmerge patches), so there is **no
  the form channel**: fold it via the CLI's `state` (or figwal `StateAt`),
  don't read it raw.
- **Closed/ceremonial trunks** (the null root and outfits) live in the same
  tree but never append: see [trunks.md](trunks.md).

## Making a large store smaller

`[store]` in `config.toml`, read when the daemon starts:

```toml
[store]
merge = "off"             # "dry-run" logs what it would save, "on" merges
gc = "off"                # "dry-run" logs what it would drop, "on" drops
request_copies_days = 7   # request copies of figaros idle this long go; 0 keeps them
```

`merge = "on"` is for a store whose `form/` directory is many times larger
than what the forms hold today (`du -sh <state>/arias/form`): forms that
change all day keep every version. Once an hour, and 5 minutes after a start,
the versions nobody needs are joined into one record: what a figaro was shown,
fork points, checkpoints and the last versions stay. A form of 161,000
versions went from 734 MB to 18.

Before you switch it on:

1. **It cannot be undone**, and figaro 0.105 and older cannot open the store
   afterwards. Copy it first: `figaro doctor snapshot <dir> --arias 0 --max-mb 0`.
2. Set `merge = "dry-run"`, restart the daemon, and read the line `form merge
   pass` in `<state>/logs.jsonl` for `bytes_saved`.
3. Set `merge = "on"` and restart again.

`gc = "on"` drops whole old segments, but nothing newer than the first moment
of the oldest study of a form, so on a form somebody has always studied it
frees nothing; the merge does. Which versions are kept, and why:
[reclamation.md](../contributing/reclamation.md).

## Entry + payload shape

Every line in an `ir/.../*.jsonl` segment is one figwal record:

```json
{"LT":3,"MainLT":3,"Payload":{...},"Meta":null,"_idx":3,"_hash":"..."}
```

`Payload` is the `message.Message`. Note the key is capital `Payload`;
`MainLT` is the foreign key into the IR timeline (it equals `LT` in the IR
channel itself, and points back at an IR LT in the related channels);
`_idx`/`_hash` are figwal sidecars: drop them when consuming.

```json
{
  "role": "user|assistant|tool_result|system|system.interrupt",
  "content": [
    {"type": "text", "text": "..."},
    {"type": "thinking", "text": "..."},
    {"type": "tool_invoke", "tool_call_id": "...", "tool_name": "...", "arguments": {...}},
    {"type": "tool_result", "tool_call_id": "...", "text": "...", "is_error": false},
    {"type": "interrupt", "tool_call_id": "...", "reason": "fault", "text": "..."},
    {"type": "image", "mime_type": "...", "data": "..."}
  ],
  "patches": [{"set": {...}, "remove": [...]}],
  "model": "...", "provider": "...",
  "stop_reason": "stop|tool_invoke|length|error|aborted",
  "logical_time": 0, "timestamp": 0
}
```

Assistant tool calls are `tool_invoke` (not `tool_call`). `patches` are
form mutations riding on user-role tics.

## Path A: the `figaro` CLI

```
figaro list                       the conversation forest (id, outfit, ver, fork, mantra…). alias: ls
figaro show                       render the bound figaro's history (last 10 turns)
figaro show <id>                  render a specific figaro (the id is positional now)
figaro show <id> -n 20            last 20 turns (paginates backwards from the end)
figaro show <id> -a               every turn, no truncation
figaro show <id> -v               verbose: include patches, thinking, usage, transitions
figaro show <id> -l               literal: raw text, no markdown (best for piping)
figaro show <id> -j               turns as raw JSON (the wire IR verbatim)
figaro status <id> -m             provider/model/ctx + derived detail (mantra, cwd, fork origin)
figaro state <id>                 the folded form snapshot (-j for JSON)
```

`show` takes the figaro id as a **positional** (or `--id`, or: inside a figaro's
own bash tool: `$FIGARO_ARIA`, or the terminal's pid binding);
turns are labeled by their **turn id** (the coordinate `send`/`fork
<id>:<turn>` address: see [trunks.md](trunks.md)). Thinking blocks render muted by
default. `figaro show` is the **only safe way** to read a live figaro: the
angelus serves through a lock-free cache, sidestepping the truncation race on
the active segment, and it stitches the trunk's node chain into one history.

## Path B: direct JSONL reads

There is **no per-figaro dir** to `cat` anymore. All IR segments for all figaros
live in the one `ir/` node tree, so direct reads are now *forest-wide* greps,
not per-figaro ones. They cannot reconstruct a single trunk's stitched history
(that needs the fork chain): use the CLI for that. Direct reads are good for
"does this phrase appear anywhere on disk" sweeps over dormant data.

```bash
ARIAS=~/.local/state/figaro/arias
```

**Grep a phrase across every figaro's IR (forest-wide):**

```bash
rg -l --color=never -g '*.jsonl' . "$ARIAS/ir" | while read -r f; do
  jq -r '.Payload.content[]? | .text // empty' "$f" 2>/dev/null \
    | rg -nH --color=never "phrase" | sed "s|^|$f: |"
done
```

**List figaros by derived message count, newest first** (from the `_meta`
sidecars, keyed by figaro/trunk id: these are the reliable per-figaro stat):

```bash
for m in "$ARIAS"/_meta/*.json; do
  id=$(basename "$m" .json)
  n=$(jq -r '.message_count // 0' "$m" 2>/dev/null)
  printf '%s\t%s\n' "$n" "$id"
done | sort -rn | head
```

**Every tool call across the forest:**

```bash
cat "$ARIAS"/ir/**/*.jsonl | jq -c 'select(.Payload.role=="assistant") | .Payload.content[]?
  | select(.type=="tool_invoke") | {id:.tool_call_id, name:.tool_name, args:.arguments}'
```

(`**` needs globstar; use `rg --files` + a loop in a plain shell. Use `rg -i`
for case-insensitive, `rg -F` for literal strings.)

## Picking a path

| Situation | Use |
|---|---|
| Figaro might be live / actively written | CLI |
| A single trunk's stitched history (across forks) | CLI |
| Pretty rendering, last N units | CLI |
| Folded form state | CLI (`state`) |
| Bulk "does X appear anywhere" grep over the forest | Direct |
| Raw `LT`/`MainLT`/figwal sidecar fields | Direct |
