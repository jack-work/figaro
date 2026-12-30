# The UI stream

How a figaro conversation reaches your terminal: the **read** wire, the
default **inline-freeze** renderer (native scrollback), and the opt-in
**transcript** pager (a live, scrollable full-screen view).

The data model behind all of this is the UI IR (`livedoc.Node`); see
[ir-convergence.md](../contributing/ir-convergence.md) for how it relates to the canonical fig
IR. This doc is about the *stream*: how nodes get to the screen.

## The shape: one turn-shaped page, pushed and pulled

There is exactly one conversation-read shape, `aria.Page`, served two ways:

- **pushed** as `figaro.aria` JSON-RPC notifications while a turn changes;
- **pulled** with `figaro.read` for initial state, paging, and desync recovery.

A connection follows a figaro after `figaro.follow` (or a prompt) naming it in
`params.figaro_id`; reads never subscribe. Follow, issue a read on
the same NDJSON JSON-RPC connection, then continue consuming pushed frames,
each of which names its figaro. Read/push overlap is allowed and application is idempotent.

```go
type Page struct {
    Parts   []TurnPart `json:"parts,omitempty"`
    More    More       `json:"more"`
    Metrics *Metrics   `json:"metrics,omitempty"`
}

type TurnPart struct {
    Turn
    From        uint64 `json:"from"`
    ClippedHead bool   `json:"clipped_head,omitempty"`
    ClippedTail bool   `json:"clipped_tail,omitempty"`
}

type Turn struct {
    ID      uint64         `json:"turn"`
    Inquiry string         `json:"inquiry,omitempty"`
    At      int64          `json:"at,omitempty"`
    LTs     []uint64       `json:"lts,omitempty"`
    Sealed  bool           `json:"sealed"`
    Nodes   []livedoc.Node `json:"nodes,omitempty"`
    Live    *Live          `json:"live,omitempty"`
}
```

A `Turn` is one exchange. `Inquiry` is the question that opened it: text on
the turn, not a node.

**An absent `Inquiry` means UNCHANGED, not empty.** A part is a delta against a
turn the client already holds, and the client keeps the question it was given.
It is restated only on the frames that ESTABLISH a turn: the `OpenInquiry`
broadcast, the first frame of each streaming suffix, the suffix close, the
seal, and every snapshot: which is every frame a client can legitimately see
first. Restating it on all of them was **38% of the bytes pushed** on a measured
tape, and 62% of a turn's wire cost in the benchmark.

A client that joined mid-turn and missed those frames recovers through the
`figaro.read` it is required to issue on connect; reads always carry it.
`Nodes` contains agent output plus steering interjections. `LTs` and each
node's source LTs are provenance only; the UI address is `(turn, node)`.

A page is a contiguous window over those coordinates. In a `TurnPart`,
`Nodes[i]` is at node ordinal `From+i`; `ClippedHead` and `ClippedTail` say the
window omitted part of that turn. Current `livedoc.Node` values may also carry
a legacy string `id` used as source/tool metadata. It is emitted on snapshots
but is **not** the UI address and must not be used for ordering, deduplication,
or delta routing.

The newest turn may carry one mutable suffix:

```go
type Live struct {
    From  uint64      `json:"from"`
    V     int         `json:"v"`
    Nodes []NodeDelta `json:"nodes,omitempty"`
}

type NodeDelta struct {
    ID    uint64                   `json:"id"`
    Set   map[string]any           `json:"set,omitempty"`
    Unset []string                 `json:"unset,omitempty"`
    Patch map[string]livedoc.Delta `json:"patch,omitempty"`
}
```

`Live.From` is the immutability boundary: node ordinals below it are closed and
will never change; ordinals at or above it may still receive deltas.

It is not the same number as the client's floor. A reader that met the turn
partway up HOLDS only its tail, and pages backward to get the rest, so the open
region's base is what has been delivered, which falls, floored by what has been
released to the ranges, which rises. Backfilled nodes that land below
`Live.From` are closed and go straight into the ranges; those at or above it
stay in the mutable region, because a node the server may still edit must have
exactly one home.

`V` is the 0-indexed frame version. `set` merges fields (and creates a node when `type`
first appears), `unset` removes fields, and `patch` splices a previous
**streamed string** using byte offsets. Three fields are streamed:
`markdown`, `output`, and `input`.

`input` is a tool's arguments **as they arrive**: the raw, still-truncated
JSON prefix: beside `args`, which is the same thing decoded and therefore
only exists once the whole object parses. It is what there is to show while
the model is still writing a large argument, and it is deliberately not
append-only: a bounded tail drops leading bytes as it slides, and the field is
cleared (an `unset`) the moment `args` lands. A `Delta` carries `del` as well
as `ins`, so a shrink is one ordinary splice and needs nothing new on the
wire. Whether the fragments arrive smoothly at all is a **provider** question:
the anthropic provider always asks for fine-grained tool streaming, and no key
turns it off.

### How a tool draws

One table in the CLI (`internal/cli/toolbox.go`, `toolStyles`) says how every
tool is drawn, keyed by the tool NAME the wire already carries. It is
presentation policy: the server has no business knowing that a shell wants a
`$`, and it is the only place any of it is written down. A second frontend
lifts the table rather than the renderer.

| field | means |
|---|---|
| `Label` | replaces the tool's name on the minimized header (`$` for shells) |
| `Headline` | the argument that speaks for the call: the command, the path |
| `Body` | an argument to draw in place of the tool's own output |
| `Diff` | the tool's whole output is a diff (`edit`) and is painted as one |

```go
"bash":  {Label: "$", Headline: "command"},
"write": {Headline: "path", Body: "content"},
"read":  {Headline: "path"},
```

An unknown tool keeps its name and takes its first argument as the headline -
the same shape as the known ones, not a special case.

```
minimized                                    expanded (Enter)
✓ $ grep -n baritone opera.md [1.4s]         ✓ bash [1.4s]
  │ … last 10 of 32 lines                      │ grep -n baritone opera.md
  │ 15:13. Figaro is a baritone.                │ timeout 240
                                               │ started 2026-08-06 01:33:48.347 EDT
✓ write /var/tmp/x/opera.md [17.2s]            │ finished 2026-08-06 01:33:48.365 EDT
  │ … last 10 of 32 lines                      │
  │ 33. Rossini's Almaviva is a tenor.          │ 15:13. Figaro is a baritone.
```

Minimized, the header carries the CALL: what a reader scanning a transcript is
looking for, and the body carries the result, clamped, each row **cut** rather
than wrapped: a preview that reflows is harder to scan than one that stops.
Expanded, the header steps back to the tool's name because the call is about to
be shown in full: the headline argument first (in the call colour, unlabelled),
then the other arguments, then `started`/`finished`, then one blank row, then
the whole output, wrapped.

`write` sets `Body: "content"`, so the file body streams in exactly the way a
command's output does, and its receipt ("Wrote N bytes") is never shown: the
content is the interesting half and the reader can see it.

The duration is **one number**: opened to finished, the model writing the call
plus the tool running it. The split is in the expanded view, where `started`
and `finished` bracket the execution and everything before `started` was
generation.

**Expansion is per node and it persists.** `Esc` clears the *selection* and
leaves the expansion alone; the way back is to select the node again and press
`Enter`, or to leave the pager. (Expansion state lives in `transcript.expanded`,
keyed by `(turn, node)`. `pruneCaches` must keep the OPEN turn: it is the live
suffix and is not in the store's window, so a walk of the window alone prunes
it as though it had scrolled out of history. That dropped a live expansion on
`Esc` and on every frame while following the tail.)

`m` is **more** in reading modes. It toggles transcript metadata and verbose
status together. Every name gets its other
spelling beside it (`atom-factory (1756f)`, or `1756f (atom-factory)` under
`ids = "short"`), and every block's address fills the blank columns at the
right of its first row, ending in the same column as the gutter marker, which
sits over its last cell. An address that does not fit is cut, never painted over
text. In an open metadata section (below) it labels the first row of each kind
(`meta`, `delta`, `comment`) and gives a figaro id its other spelling, the same
way. Toggling it repaints only the rows that changed, and it is exempt from the
painter's two-second resync, so an idle pager does not flash. It adds no
transcript rows; the status can wrap on a narrow terminal. Pressed in the
incipit it opens the pager. In insert, search and command boxes, `m` is text.

A folded multi-line value names its fold on its **label**: `content (…last 5
of 41 lines)`, and `(…first 2 of 41 lines)` once settled, because a reader
cannot otherwise tell which end they are looking at. Expanded, the note is gone
and the value wraps instead: there is nothing to count when everything is
shown.

Colour carries what the layout does not: Kanagawa springBlue for the tool name
and every argument value, fujiGray for labels, and the same dim for every rule
in the box.

### A fenced region declares its own rendering

The renderer never guesses that a line is part of a diff from the shape of the
line. Something has to SAY so, and there are two ways to say it: `edit` sets
`Diff` in the style table, which covers its whole output, and **any other tool
fences the region of its output that is one**:

````
✓ $ git diff --unified=1 retry.py [131ms]     the output as the tool wrote it:
  │ --- a/retry.py                            ```diff
  │ +++ b/retry.py                            --- a/retry.py
  │ @@ -1,3 +1,3 @@                           …
  │  def retry(fn, retries=3):                ```
  │ -    for i in range(retries):             1 file changed
  │ +    for i in range(retries + 1):
  │ 1 file changed
````

The info string is `diff`, `figdiff` or `patch`; the fence lines are
punctuation and are not drawn. Deletions and additions take the diff colours,
`@@` hunks and `---`/`+++` file headers their own, and everything outside the
region keeps the body's voice. A region left open by a stream that was cut off
still draws as a diff. The same fence in the agent's PROSE gets the same
picture: `internal/render/diff.go` holds the one painter, so a reader who knows
the `edit` block knows every diff figaro draws.

An ARGUMENT drawn in place of an output (`write`'s `content`) is not scanned: a
file that contains ```` ```diff ```` is a file about diffs, not a diff.

`y` follows the eye: a folded tool yanks its **output**, an expanded one yanks
the **call and the result**, both in full.

Two rules that are easy to get wrong:

- **A settled tool folds its arguments to the head.** Nothing is moving any
  more, so the useful part is what the call *is*, not where it stopped.
- **Only the pager has an expansion gesture**, so every other surface draws the
  minimized form. That reverses an older decision for the incipit, which used
  to draw every row of a tool's output because inline rows freeze to scrollback
  and a collapse there can never be undone. True: but written when a collapse
  was SILENT. The `… last N of M lines` banner now says what was elided,
  `figaro show` has the rest, and a 60-line file written inline buried the
  conversation it belonged to. See `ariaView.gesture`.

The argument fold note lives on the label rather than in a row of its own,
because rows are what is being rationed.

### A block's metadata: the section

Everything known about a block that is not its text is one list, built by one
function (`metaSource.entries`, `internal/cli/meta.go`) and drawn by one
(`buildAdornment`): first its metadata (address and, by kind, who sent it, the
tool, each argument, its status, timing and call id), then the form deltas it
caused, then the comments that end on it. Collapsed, the block wears **one
glyph in the right gutter**: `Δ` when it changed form state, else `✎` when it
carries a comment, else nothing.

```
> input ⑂ tusk-padlock                                                     Δ
```

`Enter` on the block opens the section under it: **one row per entry, and every
row is a pseudonode**, selected and yanked and walked by `^N`/`^P` like a node.
A snake joins the rows to the block. Its head marks the selected row and says
what kind it is (`•` metadata, `Δ` delta, `✎` comment), and parks at the anchor
as `•` when the selection is elsewhere. Each kind has its own colour.

```
✓ bash [37ms]                    (open, cursor on the mantra row)
  │ set mantra = "harness beh…
 ╭╯
 │ address   1.0 · 12/09/26 01:33:48
 │ tool      bash
 │ command   figaro set mantra 'harness behavior test'
 │ status    ok
 Δ mantra    going to test some ha… -> harness behavior test
   ▸ alice: why does this say done twice? · 1 reply  #k1
```

An entry is **one row** until you open it: a value with a newline shows its
first line and `…`, as does one wider than the pane. `Enter` (or a second
click) on an entry opens its text and nothing else, the way Enter opens a value
in the form pit (the same `formValueLines`): a field's whole value wraps under
its value column, a delta shows `- old` and `+ new`, a comment its thread.
`Enter` again closes it. It never closes the section or folds the block; that
is `Enter` on the block itself. An open thread's messages are stops of their
own; `Enter` on one closes the thread.

Three layouts, one primitive: a tool hangs the snake off a connector row under
its output, prose off the first line of its own text, and a question
**encloses** its section between its text and the rule that closes the seam, so
its snake runs down to a `╰` corner instead of up to a block. A fork is lifted
out of the question's section and into its header row, named the way every
figaro is named. Anywhere else a `runtime.forked_from` (or, in history from before runtime.*, `system.forked_from`) is a key like any other.

`c j` / `c k` open the section a comment lives in and land on it. A comment's
passage stays washed in the block's text whether or not the section is open. A
row's yank is the entry **whole**, open or not. Opening an entry or a section
repaints that message's rows and nothing above them.

A `Live` frame with deltas updates the suffix. A `Live` frame with no deltas is
a close marker for that streaming suffix; it does **not** necessarily finish
the whole turn, because another model/tool round may follow. A client promotes
what it materialized only when the close marker's `V` matches its highest seen
version. On mismatch it re-reads from its highest fully sealed turn. A part with
`sealed:true` is the distinct, final signal that the entire turn is immutable.

### The queue: interrupt disposition, identity, and refusals

Prompts accepted while a turn is running wait in the figaro's queue.
`figaro.queued` reads it (`{"include_carriers":true}` adds the empty-text
form carriers, which the default omits, as it always has);
`figaro.queue.update` and `figaro.queue.delete` mutate it. There is no create
method: `figaro.qua` IS the create.

`figaro.interrupt` takes an explicit disposition for the queue, defaulting to
`keep` so a client that predates the field is unchanged:

```json
{"queue": "keep"}     // stop the turn; the queue is answered next
{"queue": "clear"}    // stop the turn and drop the queue
→ {"ok": true, "cleared": false, "epoch": "…", "queue": [ … ]}
```

`queue` in the response is the queue **as of the hangup**: one field, one
meaning, and `cleared` says whether those messages were removed. On the clear
path the drain happens BEFORE any fold, so what comes back is verbatim: one
entry per message, each with its own id: which is what makes it worth
persisting.

**Coalescing is a property of DRAINING, not of interrupting.** All three drain
sites: the idle drain that opens a turn, the two mid-turn drains that steer
one, and the interrupt: fold the contiguous run of queued prompts into one
message: texts joined by a BLANK LINE (a lone newline is a soft break in
markdown, so the screen would rejoin them), form input merged in queue
order so a later value wins. **A queued `set` or `fork` is a barrier** that is
never crossed. A lone prompt is passed through unchanged.

An interrupted turn **never drains**: a round that opened with a cancelled
context cannot answer what it lifts, and prompts lifted there were committed to
the log and then abandoned unanswered. They stay queued, and the next turn asks
them.

**Identity.** A queued message is `(epoch, id)`. `id` is a small dense counter;
`epoch` names the INBOX GENERATION, minted afresh every time an agent is
constructed. Ids restart with it, so a mutation must present the epoch its ids
were read against; a mismatch is refused as `stale` and nothing is mutated. The
epoch is compared only for equality, and is a string on the wire because a
64-bit nonce would lose precision in a JSON number.

**Refusals are results.** Both mutators succeed at the RPC level and report one
outcome per requested id (`deleted`/`updated`/`rejected`), in request order.
Neither response has a summary `ok` field: reading the outcome is the only way
to learn anything. The reason set is closed: `committing`, `committed`,
`merged` (with `into`, the surviving id), `stale`, `unknown`, `closed`, and
the JSON-RPC error channel is reserved for transport and malformed requests.

`turn.done` is the only control notification. Its params are
`{"reason":"...","idle":true|false}`: the turn ended, and `idle` says whether
queued work remains. It is not transcript content and does not replace the
sealed `figaro.aria` frame.

The current `figaro.read` request predates turn addressing, so two field names
retain LT-era spelling. Forward catch-up uses `sinceLT` as a **turn cursor**;
backward paging uses `before` plus `before_node`; `limit` is a byte budget. See
[turns.md](turns.md) for the exact current requests,
pagination rules, types, and worked examples.

### Connection and endpoint discovery

The daemon listens on one endpoint, a local Unix-domain socket; the transport
payload is JSON-RPC 2.0 with one JSON object per line. The runtime root is
`$FIGARO_RUNTIME_DIR` when set, otherwise `$XDG_RUNTIME_DIR/figaro`, otherwise
the platform temporary directory plus `figaro`. On Windows the last case is
normally `%TEMP%\figaro`. The endpoint is `angelus.sock`; there are no per-figaro
sockets.

Every figaro request names its figaro in `params.figaro_id`, an id or a unique
prefix of 4+ characters. Follow the figaro,
then issue an idempotent catch-up read, and keep one reader consuming
interleaved responses and notifications. Neither wakes the figaro; it wakes on
the first request that needs a turn loop, which for a transcript or a pager is
never. See [reclamation.md](../contributing/reclamation.md).

```json
{"jsonrpc":"2.0","id":1,"method":"figaro.follow","params":{"figaro_id":"a0000074"}}
{"jsonrpc":"2.0","id":2,"method":"figaro.read","params":{"figaro_id":"a0000074","sinceLT":0,"limit":65536}}
```

A follow may name the channels it wants: `"channels": ["forms"]` receives
`form.delta` only, `["transcript"]` receives `figaro.aria` and `turn.done`
only, and a follow that names none receives both.
`figaro.closed` reaches every follower whatever it named. Following again
replaces the channels; a prompt on a figaro already followed keeps them. A
daemon that has this lists `follow.channels` in `figaro.hello` capabilities.

```json
{"jsonrpc":"2.0","id":1,"method":"figaro.follow","params":{"figaro_id":"a0000074","channels":["forms"]}}
```

`figaro.unfollow` with the same `figaro_id` releases one follow on a live
connection: that figaro's frames stop and its hub forgets the connection,
while the connection's other follows go on. It answers `{"released": true}`
if the connection was following, `false` otherwise, and never wakes anyone.
A daemon that has it lists `unfollow` in `figaro.hello` capabilities.

```json
{"jsonrpc":"2.0","id":3,"method":"figaro.unfollow","params":{"figaro_id":"a0000074"}}
```

Each connection has its own outbound queue, so a reader that falls behind
never holds up the figaro or its other followers. The daemon drops a
connection whose queue passes 16 MiB, or one with a single write stalled for
30 s while more waits. A stall is noticed only when the next frame for that
connection arrives: a connection that stalls with nothing after it holds one
frame and one goroutine until it disconnects. All of a daemon's endpoint queues
also share one budget, `[endpoint] outbox_budget_mib` (192 by default): past it,
the connection furthest behind is dropped, so many connections that stop
reading cannot add up. The rule has one known cost: if many small
connections that stopped reading push the total over while a reading client
briefly holds the largest queue (one big reply in flight), that reader is
the one dropped. It reconnects; nothing is lost, and a per-principal cap
would close the gap if it ever matters. A unix client sees the socket close; a web client
gets close code 1008 with the reason. Either way the client reconnects,
follows again and reads to catch up, as after any disconnect.

A full frontend can also call `figaro.qua`, `figaro.interrupt`,
`figaro.context`, `figaro.form`, `figaro.set`, `figaro.outfit`,
`figaro.queued`, `figaro.queue.update` and `figaro.queue.delete` the same way;
creation, listing, forking, promotion, and lifecycle operations are daemon
methods. Request ids are integers in the current
`jkrpc` framing.

Node types: `prose` (assistant markdown), `thinking` (extended-thinking),
`tool` (an invocation folded with its streamed input and result), and `steering` (a user
message injected mid-turn: see below).

### Protocol stability TODO

The protocol is usable by alternate frontends, but it is not yet a public
contract. `figaro.hello` carries a protocol version and capabilities, and the
CLI still compares its exact build revision with the angelus because wire
shapes change between builds. Clients that cannot dial a unix socket use the
web endpoint (WebSocket, see `[endpoint.web]` in `ARCHITECTURE.md`). Before
independent frontends are treated as supported clients:

1. define compatibility and required/optional-field rules; and
2. publish the wire structs and delta-folding client outside `internal/` (plus
   a language-neutral schema for non-Go clients).

Until then, external clients should be revision-pinned. Every call is
authorized against the caller's principal (see Authorization in
[architecture.md](architecture.md)), so a client holds exactly the verbs its
policy grants.

## Default view: inline-freeze, in native scrollback

The default `Incipit` renderer (`internal/livelog/render`) draws **inline** -
no alternate screen. The consequence is the headline feature:

> **Your terminal's own scrollback owns the conversation.** Closed turn slices
> are printed once and never touched again, so scrollback, search (your
> terminal's `/`), mouse selection, and copy all work on the real transcript -
> Figaro does not capture the screen or hold it hostage in a pager.

The mechanism that makes this safe: the **immutability boundary is the resize
boundary.** Closed nodes freeze to scrollback exactly once; only the open turn
suffix is a live, redrawable region. A terminal resize therefore repaints just
that bounded suffix: committed history is never reflowed or duplicated.

Each turn opens with one dim full-width rule and renders its inquiry above the
agent nodes. The assistant reply ends with the id·time **bookend** (gated on the
`status_line` config).

Inline keybindings while a turn streams:

| Key | Action |
| --- | --- |
| `m` | open the pager and toggle transcript metadata and verbose status |
| `Ctrl-T` | open the transcript pager (below) |
| `Ctrl-D` | end the turn |

### The inherent inline limit

Inline rendering is clean at normal pane sizes. The one case it cannot fix:
shrinking the pane **shorter than the live suffix** makes the *terminal itself*
scroll content into native scrollback before figaro's code runs: unreachable
for in-place repaint. This is a property of inline drawing, not a bug; the
alternate-screen transcript (no scrollback to lose) is the escape hatch when you
want a guaranteed-stable, scrollable view.

## Opt-in: the live transcript pager

Press **`Ctrl-T`** to open the transcript, a full-screen, alternate-screen
pager over the *whole* conversation that **keeps streaming live** while you
scroll. `figaro listen` and `figaro replay` open in it and have no inline view
at all: there Ctrl-T does nothing, Esc only cancels what is open, and `q` with
no pit open (or Ctrl-D) ends the session. It shares the same `aria.Client`/range store as the inline view. On
entry it pulls a recent backward page, fetches older ranges on demand, and
continues folding live pushes, so both views render the same content; only the
active view paints.

Backward paging anchors on a real node coordinate, never the zero anchor: the
wire reads that as the tail, so a pager holding nothing but a live suffix would
fetch the page it is already showing and stop at a floor that is not one.

What a command reports rides the status bar, at the left: `sent`, `forked …`,
a refusal. The bar holds two reports, newest first; the newest keeps its width
and the older is cut to fit beside it, or leaves the bar when there is no room.
Each retires on its own clock, a progress report (`…deciding`) is replaced by
the result rather than kept beside it, and a question waiting on `y`/`n`
stands alone. Only a report of several lines, which no single row can hold,
opens a row above the bar. All of them, whatever the bar showed, are in the
notifications (`space n`).

Alternate screen is the right tool *here specifically* because it's a deliberate,
toggled view: it gives a guaranteed-stable, scrollable surface without occluding
your shell history permanently: on exit, the terminal restores your normal
screen and figaro reconstructs the inline scrollback so it reads as though you'd
run `figaro show` (full content above, cursor below).

**These are the DEFAULTS.** Any of them can be moved in
`~/.config/figaro/keys.toml`, and the leader (Space) can be filled; see
[keys.md](keys.md). `figaro keys` prints the map actually in force. The help
pit follows a remap, so it shows your map rather than this one.

| Key | Action |
| --- | --- |
| `10` before a key | repeat a motion: `10k`, `3d`, `10bk`. The bar shows the number; Esc drops it. See [keys.md](keys.md) |
| `j` / `k` | line down / up |
| `u` / `d` | half-page up / down |
| `gg` / `G` | top of the retained buffer / bottom |
| `↓` / `↑` | line down / up |
| `PgDn` / `PgUp` | half-page down / up |
| `Home` / `End` | top / bottom |
| `/` / `?` | literal string search, forward / backward. Inside a drawer it searches THAT drawer: a list's rows, or the composer's draft. `n` / `N` repeat it, in the drawer or in the conversation |
| `:` | the command line: any figaro verb, or a coordinate (`:12`, `:12.3`, `:0`). With a highlight up it opens holding `<,>`. See [quoting.md](quoting.md). |
| `>` | the COMPOSER: type or paste a prompt, newlines and quotes intact. `^S` sends, `Enter` is a newline, Tab completes `@refs` and paths. With a highlight up it opens holding `<,>`, so the prompt quotes the passage. See [quoting.md](quoting.md) and the table below. |
| `e` / `Enter` | open a tool's body / both the body and the form deltas (and a quoted passage, which folds to three rows until asked). Enter is the ONLY key that opens a delta list. In a pit, Enter is the row's own action: a form value opens, a queued message opens in full under its row (again, from any of its rows, folds it; `j`/`k` walk it, `F` gives it the pane, `y` yanks it whole), a listing row attends |
| `b j` / `b k` | next / previous message typed under the figaro's `duke-title`, or as `user`: letters of figaros and scripts are passed over, a message typed into a running turn is not. It reads on through history that is not on the screen yet |
| `f j` / `f k` | next / previous fork point (the block whose `⑂` the question's header carries) |
| `c j` / `c k` | next / previous comment; Enter on one opens its thread. See [quoting.md](quoting.md) |
| `a` | attend the figaro that fork point came from; in a list, the selected row's |
| `^` | attend this figaro's parent, or say it is top-level |
| `l` / `L` | the topology in the pit: `l` opens this node and every fork down to the attended figaro, cursor on it, opened whole: its own forks, then its own form folded as `:state` folds it, all in the first frame it draws. `l` or → on any figaro row opens it the same way; `L` runs `:ls --more`, the full form tree with each figaro's other keys. `:ls` is `l`; `:troupe` opens at the topology root |
| `x` / `X` | in a list, kill the figaro the selected row names, asking first / at once; in the queue, drop the message |
| `y` / `n` | answer that question (Esc is no). Nothing else is read while it is up; the sentence rides the bar's alert and `[y/N]` its command slot, so the question costs no height |
| `h` | the help panel |
| `v` / `V` | visual mode: a cursor, then a highlight by character / by line. In it, Enter selects the node under the cursor (then `e` expands it); `e` itself stays the word-end motion; `a` attends the highlighted id or the word under the cursor, and hands anything else to your editor (`editor` under `[cli]`) when it is a file |
| `y` / `Y` | copy the selection / copy its coordinate `<lt.block:a-b>!` |
| `m` | more: each name beside its other spelling, every node's address in its spare columns |
| `Ctrl-O` / `Ctrl-I` | back / forward through this shell's history of attended figaros (`:back [n]`, `:forward [n]`, or `:aria-back`/`:aria-forward`; `:history` lists it). The daemon keeps it with the shell's attendance, so every pager on the shell and `figaro back`/`forward` share one cursor, and it outlives the pager. Every attend is an entry, an attend after a back drops what was ahead, the newest 50 are kept, and a figaro killed or reaped since is passed over |
| `q` | close the open pit; with none open, end the session (a send or a listen). The turn keeps running |

A pasted paragraph needs no key at all: with no box open, a paste opens the
composer and lands in it, because a paragraph arriving in a pager is a
prompt being written. Bracketed paste is on while the pager is up, so the
payload is taken as text rather than replayed as keystrokes.

### The composer has two modes

`>` opens it in INSERT, which is the readline box every other box here is.
`Esc` drops into NORMAL, where the pager's own vocabulary points at the draft.
The sigil is the whole indicator: `>` insert, `✎` normal.

| Key | In normal mode (`✎`) |
| --- | --- |
| `h` `j` `k` `l` · arrows | the cursor, by character and by line |
| `w` `b` `e` · `0` `^` `$` · `gg` `G` · `{` `}` | word, line and buffer motions, vim's |
| `i` `a` `I` `A` | back to insert: here, after, line start, line end |
| `v` / `V` | mark by character / by line; again drops it |
| `y` | copy the mark, or the whole draft when nothing is marked |
| `/` `?` `n` `N` | search the DRAFT, not the conversation |
| `F` | the drawer takes the pane |
| `:` | the command line, over the drawer: closing it comes back to the draft |
| `Esc` | drop the mark, else put the drawer away (the draft survives; `^C` spends it) |
| `^S` · `M-Enter` | send, from either mode. **`^S` is the portable one**: Windows Terminal and conhost claim Alt+Enter for their own fullscreen toggle, so it never reaches figaro there |

There are no editing verbs (`d`, `c`, `x`, `p`, `r`): a draft is written in
insert mode, and this mode is for reading one, marking part of it and
searching it. With more already enabled, the drawer's gestures appear in
the rule above it.

**A search targets whatever drawer is open.** `/` with the composer up
moves the draft's cursor; with a list up it walks that list's rows, and `n`/`N`
repeat it there. The box says which with one glyph before the sigil: `✎/`,
`웃/`, `𝄚/`. With nothing open it is the conversation, as before.

A listing opens with the cursor on the figaro you are attending, not on the top
row. `x` and `:kill` ask before they kill. The question holds the keyboard and the
bar, and nothing else: the sentence is the bar's alert, `[y/N]` is its command
token, and the view underneath is untouched. `X` on a row does the same work
with no question. Killing the figaro on screen moves the pager to the row the cursor
falls onto, else the history's previous figaro, else the parent, and ends the
session only when there is none of the three.

### Coordinates and the `:` jump

**`m` in the pager also draws every node's address** in the spare columns
of its first row: `12.3 · 01:23:45`: turn id, node id, and when the node was
written. Every open metadata section carries it as its first row. The
turn's opening question is addressable at virtual node id `-1`. Its turn
number is always visible at the right of the input heading, including the
sticky and expanded headings, regardless of more.

**`:` opens a command line that accepts one of those addresses.**

| Typed | Goes to |
| --- | --- |
| `:12` | the head of turn 12 |
| `:12.3` | node 3 of turn 12 |
| `:12.-1` | turn 12's question |
| `:0` | the beginning of the figaro |

The landing snaps: the target's first row goes to the top and the selection is
placed on it, so you can see what you were sent to.

`:0` is a **sentinel, not an address**. Turn ids are dense and 1-based within an
figaro, but a forked figaro continues its parent's numbering, so a fork's first turn
is not turn 1, and `Anchor{Turn: 0}` means *unset* on the wire, so asking for
it on a backward read returns the tail. `:0` therefore means "the lowest turn
that actually exists", found by walking back until the store says there is
nothing older.

`gg` is unchanged and still means **the top of what is loaded**: the cheap
gesture, no paging. Once a conversation is long enough to page these are
different questions, so they are different keys.

A target that is not loaded is walked toward through the ordinary backward
paging path, **bounded**; if it cannot be reached, the footer says so rather
than hanging or landing somewhere else. `:` and `/` are each literal text inside
the other's box.

**A hole is not a turn.** The window can contain gaps, a `N turns not loaded`
rule where history was evicted or arrived non-contiguously, and a gap entry
carries turn `0`, an id no figaro issues. A coordinate that lands inside one is
*not yet*, never *absent*: the walk stays up, asks for that hole to be filled
(even one the viewport cannot see), and **snaps to the real turn once the entry
is ungapped**. `:0` likewise waits rather than landing on the sentinel standing
where the beginning will be. What cannot exist: past the live tail, or below a
proven floor with no hole: is still answered honestly and at once.

The arrow cluster is an alias for the letter motions, and: like them: pressing
one while a turn streams inline opens the pager first, so the gesture acts on
arrival instead of looking like a dead keyboard.

### The `:` box is a readline line, and the pager's keys stand down inside it

While the box is up it holds **readline's emacs keymap**, not the pager's. That
includes the keys the pager reserves for itself everywhere else: `^C`, `^D`,
`^L`, `^O` and `^T` mean what bash means by them in here, and go back to
meaning detach/interrupt/listen/jumplist the moment the box closes.

| Key | Does |
| --- | --- |
| `^A` / `^E` | start / end of line |
| `^B` / `^F` · `←` / `→` | character left / right |
| `M-b` / `M-f` · `^←` / `^→` | word left / right |
| `^D` | delete forward, **on an empty line, close the box** |
| `Backspace` / `^H` | delete backward |
| `^T` / `M-t` | transpose characters / words |
| `M-u` / `M-l` / `M-c` | upcase / downcase / capitalize the word |
| `^K` / `^U` | kill to end / to start |
| `^W` | kill the shell word behind the cursor (whitespace-delimited) |
| `M-d` / `M-DEL` | kill the readline word forward / back (alphanumeric) |
| `M-\` | delete the whitespace around the cursor |
| `^Y` / `M-y` | yank the last kill / rotate the kill ring |
| `^P` / `^N` · `↑` / `↓` | previous / next in history |
| `M-<` / `M->` | first / last history entry |
| `^R` / `^S` | incremental history search backward / forward. **In the composer `^S` SENDS instead**: a box with a prompt history worth walking and a box with a draft in it are different boxes, and Alt+Enter is unreachable on Windows |
| `M-p` / `M-n` | history search on what you have typed as a prefix |
| `M-.` / `M-_` | insert the last word of the previous command (repeat to walk back) |
| `^_` / `M-r` | undo one edit / revert the line to how it was fetched |
| `Tab` · `M-?` / `M-*` | complete · list candidates / insert them all |
| `^L` | repaint |
| `Esc` / `^[` · `^C` / `^G` | leave: a search, then the completion menu, then the box |

**`Esc` (and `^[`, which is the same byte) is the ladder out, one rung per
press**: it ends a running `^R` search first, then dismisses the completion
menu, then closes the box. `^C` and `^G` skip the rungs and abandon the line.

Two consequences worth naming:

- **`^D` does not detach while the box is open.** It edits. On an empty line it
  closes the box, and the `^D` after that detaches exactly as it always did,
  the escape hatch is one press further away, not gone.
- **`Esc` is also the Meta prefix.** A terminal sends `M-b` as the two bytes
  `ESC b`. Inside the box, `ESC <key>` is therefore a Meta chord (an unbound one
  is swallowed rather than closing the box); outside it, where nothing binds
  Meta, `ESC` is still a plain Escape followed by an ordinary key. On a terminal
  that reports modified keys (`CSI u`), no ambiguity arises at all.

Not bound, deliberately: `^V`/`^Q` (every printable byte is already literal text
here), the `^X` prefix map and its macros, the mark (`M-Space`, `^X^X`),
character search (`^]`), `M-#`, and numeric arguments. `keymap.go` carries the
reason next to each.

These tables are a summary. The canonical list is the **keymap** in
`internal/cli/keymap.go`: one declarative row per binding: the chord, the modes
it is live in, whether it opens the pager from incipit, its action, and its help
text. The `?` panel is generated from it, so what the pager tells you about
itself cannot drift from what it does.

At the bottom the view **follows** new output live (the status bar shows
`(live)`); scroll up and it holds position while the conversation grows beneath
you. Messages that close while you're paging flush to the inline scrollback when
you exit, so nothing is lost. If the turn finishes while you're reading, the
command stays open until you close the pager.

### The pager can open without being asked

Three endpoints reach it, and **every one of them reads the figaro's tail first**:

| endpoint | when |
|---|---|
| `Ctrl-T` / `Ctrl-L` / `figaro listen` | you asked |
| an open turn taller than the viewport | it cannot be painted inline |
| a resize that shrinks the viewport under the live region | same, from the other side |

The last two are **automatic promotions**, and they used to open on nothing but
the turn being streamed: no history above it, `More.Before` never set by any
wire answer, and so the pager concluded that the question you had just typed was
the beginning of the figaro: scrolling up found nothing, forever. The read is now
owed by the promotion itself (`livelogTurn.enterPager` → `catchUp`) and runs
**off the render lock**, since one of its callers is the frame path. A failed
read is not a floor: the claim is released so a later gesture retries.

### The selection is a wash, and it covers the block

A selected block is **lifted one step off the pane**, the focused one a step
further, and that is the whole cue: no bar, no glyph, nothing in the margin
(the left column belongs to the adornment's snake, and a bar there said what
the wash already says). The lift runs the full width of every row the block
owns, its chrome rows included, so the band a reader sees IS the block.

The wash also closes over the chrome BETWEEN washed rows and over the rule that
fences the box beneath them: select a question and the heading, the text and
the seam under it lift together. It stops at the first row of a block that is
not selected, and at the rule that closes the box, corner glyph and all (the
adornment's snake closes into a `╰`, and a band that only knew `─` washed the
answer's voice header on the way past).

**A selected row is never under the header.** The pinned question COVERS the
first rows of the viewport rather than pushing them down, so the floor a
selection scrolls against is the offset plus the header's height. Walking a
delta list upward with `^P` pushes the conversation down a row at a time
instead of parking the cursor somewhere the reader cannot see it.

Colour is the only channel here. A terminal with colour off shows no selection
cue at all, which is the deliberate end of a cue that used to be drawn twice.

### Where a rule meets a gutter

The pager pins the question you are inside to the top and closes the
conversation with a rule at the bottom. Both rules are crossed by the gutters
that run down the left of thinking, steering and tool blocks, and a **junction**
(`┬` above, `┴` below) is drawn where one is.

A stroke says ONE thing: *this line goes on past the rule*. Each side is asked
separately, so all four glyphs happen:

| | the gutter above is cut | it is not |
|---|---|---|
| **the gutter below is cut** | `┼` | `┬` |
| **it is not** | `┴` | `─` |

"Cut" is a question about the BLOCK, not about the glyph on the next row: the
row the reader sees carries a gutter, and the row the chrome hides just beyond
it either draws the same gutter or belongs to the same block. That second half
is what a tool needs. Its header row (`✓ $ grep …`) carries no gutter while its
body does, so a rule between them cuts one line and wears `┬`; a rule above a
tool that BEGINS under it wears nothing. A quoted question works the same way
from the other side: one line of it ends against the rule and draws nothing,
several lines run under the header and draw `┴`, and if the row below is cut
too the two strokes meet as `┼`.

`joinRule` in `transcript_sticky.go` is the whole of it, and both the header
and the floor call it, which is why they cannot disagree again: the floor used
to draw no junctions at all while the header drew one unconditionally. The
floor never wears a down stroke; there is nothing under it but the status bar.

## Steering: messages mid-turn

A message sent to a **busy** figaro does not wait for a new turn: it folds into
the *current* turn as a **steering** node, which the model reads on its next
round. In the stream it appears as a `steering` node (rendered under a
`↳ input` gutter) positioned where it arrived, inside the agent's turn. The
client tells "my turn is done" from "a turn ended with my steer still queued"
via `turn.done`'s idle flag, so a steering send waits for *its own* completion.

**Timing is the whole rule, and there is no flag.** One command, identical
whether or not the figaro is busy: arrive while a turn is running and you steer
it; arrive when nothing is running and you open a turn. A steer is not a turn,
so it does not get one.

The classification is made in exactly one place: **the code that drains the
queue into a turn**: because that is the only point that knows the turn
boundary as the agent itself sees it, rather than as a client call returning.
Nothing upstream declares it and nothing downstream may override it. The
`steering` bit is persisted so a replayed log classifies the same way it did
live.

> Steering is a server-side feature (the mid-turn drain). It requires a daemon
> built with it; an older long-lived daemon will queue the message as a separate
> turn instead. `figaro stop` cuts the daemon over to a fresh binary.
