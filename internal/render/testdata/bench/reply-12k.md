# Canonical keymap: one declared file for every key, its description and its docs (draft 1, for review)

date: 2026-11-26
source: Figaro Engineer XXXI (7a440966), for the owner's ask 11-25 22:xx; read against figaro v0.88.0 (56c89e34f)
handle: fleet.lane.figaro.daemon-releases

## What is there today

- Actions: `keyActions` in internal/cli/keymap_defaults.go. There are 126 named verbs, each with Go functions per mode (`named("down", atPagerOpens(inTranscript, pagerLineDown), ...)`). Their modes come from the code. None has a description.
- Bindings: `defaultLayers` (same file). 18 layers in precedence order, 4 of them prefixes (g, fork, comment, leader), 176 bindings as `bind(keys, action, helpID)`.
- Descriptions: a separate enum (`helpID`, 63 values) and `helpRows` in keymap.go, joined to bindings by id. 46 of 176 bindings carry `helpNone` and are hidden. 22 actions have no row at all (question-prev, aria-forward, fork-next/prev, comment-next/prev, notifications, insert-after/home/end, fullscreen, cmd-history-first/last, and others). One row ("(in :) ^A ^E ^W ^K ^Y") stands for 22 actions. Several rows have hand-written key prose ("j/k · u/d · gg/G") that is printed instead of the live keys until the user rebinds one.
- User file: ~/.config/figaro/keys.toml (internal/keyconf). It has two shapes: `[bind.<layer>]` and `[layer.<name>]` + `[layer.<name>.bind]`. Multi-key strings like `"j Down"`, `""` to unbind, and `":cmd"` command bindings are allowed.
- Output: `figaro keys` (layers and bindings), `figaro keys actions` (names and modes), `doctor keys`. None prints descriptions, none has JSON. keys.md has two generated tables (layers, actions) that a test keeps in sync.
- Keys outside the map:
  - (a) the daemon's form views declare row keys on the wire (`rpc.ViewAction.Key`: Enter attend, x kill, r restore, X purge, Enter use-model in internal/angelus/form_views.go). The pager matches these bytes in formView.actionFor/OwnsKey before the keymap sees them.
  - (b) the notifications pit's `f` filter is hard-coded in notificationsView.Key.
  - Neither appears in `figaro keys`, and neither can be rebound.
- What does not fold everything: the form pit has `l`/`h` (branch-open/close) only. Lane dividers-detergent is adding branch-open-all / branch-close-all.

## Prior art read

- Helix (config.toml `[keys.normal]`, nested tables for minor modes, `no_op` to unbind; descriptions live in code, in `static_commands!`).
- VS Code (keybindings.json: `{key, command, when, args}`; `-command` removes; commands carry titles).
- Emacs (every command has a docstring; `C-h k` describes a key, `describe-bindings` lists all).
- Neovim (`vim.keymap.set(..., {desc=...})`, which which-key renders).
- tmux (`bind-key -N note`, `list-keys -N`).
- Kakoune (`map ... -docstring`).
- zellij (KDL modes, `clear-defaults`, `shared_except`).
- bubbles/key (`WithKeys` + `WithHelp`, a help view from the bindings).

The common lesson is that a description belongs to the command, and the binding says only which key and where. Emacs and Helix put the doc on the command, VS Code the title. The help panel is generated from both. figaro's mistake is that the description hangs off a third thing, the help row.

## Proposal

One TOML schema, used for both the shipped map and keys.toml. The shipped map is `skills/figaro/reference/keymap.toml`, embedded in the binary (as keys.example.toml is now) and readable by people and agents next to keys.md. keys.toml is an overlay of the same schema: a deep merge, table for table.

Go keeps only what must be code: the modes (an enum) and the implementation registry (action name -> function per mode). Everything a person reads or rebinds is in the file.

```toml
schema = 1

# Modes are code; this names and explains them. A set is usable wherever modes are.
[modes]
incipit    = "streaming inline; the pager is not up"
transcript = "the pager, nothing else open"
visual     = "v / V: a cursor or a highlight is up"
list       = "a pit with rows has the keys"
panel      = "a pit that is not a list (help, status)"
command    = "the : line, the composer's insert mode, an ask"
search     = "the / box"
composer   = "the > drawer in normal mode"
confirm    = "a y/n question is up"

[mode-sets]
pit     = ["panel", "list"]
reading = ["transcript", "pit", "visual"]
pager   = ["transcript", "search", "command", "pit", "visual", "confirm", "composer"]
all     = ["incipit", "pager"]

# The help panel, top to bottom. Every action sits in exactly one section (a test).
[section.leave]   title = "Leaving"        actions = ["leave", "detach", "interrupt", "hang-up", "hang-up-drop"]
[section.move]    title = "Moving"         actions = ["down", "up", "half-down", "half-up", "top", "bottom", "left", "right", "word-next", ...]
[section.search]  title = "Searching"      actions = ["search", "search-back", "find-next", "find-prev", "search-hit-next", ...]
[section.pits]    title = "Pits and forms" actions = ["list", "list-home", "recent", "form", "branch-open", "branch-close", "branch-open-all", "branch-close-all", ...]
[section.compose] title = "Composing"      actions = ["compose", "send", "insert", ...]
[section.line]    title = "The : line"     actions = ["cmd-home", "cmd-end", ...]
# ... sections for selection, travel, clipboard, panels

# Every action, once. summary is required (a test fails on an action without one);
# in.<mode> is optional, for an action that means different things by mode;
# pair folds two actions into one help row; doc points into skills/figaro.
[action.down]
summary = "down one"
pair = "up"
in.transcript = "scroll the conversation down a line"
in.visual     = "move the cursor down a line"
in.composer   = "move down a line of the draft"
in.list       = "select the next row"
doc = "reference/keys.md#motions"

[action.branch-open]
summary = "open the branch under the cursor"
pair = "branch-close"
doc = "reference/forms.md#the-form-pit"

[action.branch-open-all]
summary = "open every branch of the form"
pair = "branch-close-all"

[action.row-kill]                     # was the daemon's Key "x"
summary = "kill the row's figaro, asking first"

# Layers: precedence is `order`, highest first. Prefix layers are outside the order:
# a key arms them. One key per entry; Enter claims CR and LF, ^N claims 0x0e and
# its CSI-u report, so the 0x0a / 0x0e alias entries go.
order = ["confirm", "search", "command", "composer", "visual", "pit", "list",
         "transcript", "pager", "reading", "conversation", "clipboard", "motions", "session"]

[layer.pit]
modes = ["pit"]
[layer.pit.bind]
a     = "attend"
Enter = "activate"
l     = "branch-open"
h     = "branch-close"
z     = "prefix:z"             # zR / zM, as vim's folds
x     = "delete"
X     = "delete-now"

[layer.z]
prefix = true
modes = ["list"]
[layer.z.bind]
R = "branch-open-all"
M = "branch-close-all"

[layer.g]
prefix = true
modes = ["transcript", "visual", "composer", "list"]
[layer.g.bind]
g = "top"

# A binding is a string, or a table when it needs more:
[layer.user.bind]
M-e = { do = ":toggle system.methods.enabled", summary = "reasoning-effort method off / on" }
```

keys.toml overlays it in the same words:

```toml
[layer.motions.bind]         # patch a shipped layer
"^F" = "half-down"
d = ""                       # unbind; nothing below shows through

[layer.user.bind]            # the top layer, every mode (figaro keys bind writes here)
M-s = "sticky"

[layer.panels]               # a layer of your own
modes = ["transcript", "pit"]
prefix = true
[layer.panels.bind]
h = "help"
```

### What it produces

- The help panel, generated: section headings, one row per action or per pair, and keys always the live ones (the hand-written key prose goes).
- `figaro keys` (text, with a summary column) and `figaro keys -j`: the merged document plus provenance (default or user) per binding.
- `figaro keys effective [<mode>]`: what every key does in a mode after precedence. Since layers shadow, this is the truly complete listing.
- `figaro keys describe <key> [<mode>]`: the Emacs `C-h k`. It shows the layer that claims the key in each mode, the action, its per-mode text and its doc path.
- keys.md: tables generated from the same file (the existing marker test, now with summaries).
- figaro-forms `keymap.gen.ts` from the conformance generator (as commands.gen.ts is now), so the web client shows the same help and binds the same names.

### What changes in the code

1. Add skills/figaro/reference/keymap.toml (embedded via figaro.Skills). Delete `defaultLayers` from keymap_defaults.go and the `helpID` enum, `helpRows`, `userTouchedHelp`/`touchedHelp` and the help-key prose from keymap.go and keymap_user.go. `keyActions` stays as the registry (names and functions), with no text.
2. internal/keyconf: one `File` (schema, order, modes, mode-sets, section, action, layer) with a binding that decodes from a string or a table. `Merge(shipped, user)` replaces `overlayLayers`. `Set`/`Forget`/`Render` and the in-place editor (rewrite.go) speak only `[layer.<name>.bind]`.
3. compileLayers takes the merged file. Its checks (unknown action, prefix arming a prefix, an action meaning nothing in the layer's modes) stay. The user refusals (^C, Enter/Esc/printables in text boxes) now run on the shipped file too, so a bad default fails a test rather than a user. The key parser grows the dual-encoding rule for Enter and the ^letters; `0x..`/`csi:` stay for the rare exact case.
4. Help rendering (helpBody, helpKeysFor, helpModeQualifier) is rebuilt over sections and actions.
5. keys.go: `-j`, `effective`, `describe`; renderLayers and renderActions gain summaries.
6. Row keys come into the map. Today:
   - rpc.ViewAction carries `key`, and the pager matches it before the keymap (form_edit.go actionFor/OwnsKey, transcript_keys.go viewTakesKey).
   - The notifications pit's `f` is hard-coded.

   After: ViewAction carries `action` (a name such as `row-kill`, `row-restore`, `row-purge`, `use-model`, `attend`), the pit layer binds keys to those names, and dispatch finds the selected row's view action by name. `f` becomes `notifications-filter`. This removes the only keys `figaro keys` cannot see.
7. Tests:
   - The two behaviour goldens (testdata/keymap/pager.golden, input.golden) are byte-identical before and after. That proves the move changed no key.
   - Every registry action has an entry with a summary and sits in one section, and every entry names a registry action.
   - `in.<mode>` names only modes the code implements.
   - doc paths resolve to a file in the embedded skills and a heading anchor in it.
   - The help panel golden changes once, reviewed.
   - The recipes test runs on the new example file.

### Breakage, named

- keys.toml: `[bind.<layer>]` and multi-key strings (`"j Down"`) stop parsing. The owner's file has three lines under `[bind.user]`; it becomes `[layer.user.bind]` in the same change.
- Wire: `ViewAction.key` becomes `action`. Consumers are figaro-forms wire.ts and view/flatten.ts, and its demo FormPanel. They ship together as one figaro minor and one forms minor.
- Help panel text: rows are regrouped, and the hand-written key column goes.

## Open for the owner

1. TOML (matches config.toml, outfits and keys.toml; comments; already a dependency), with JSON as the export only?
2. The shipped map in skills/figaro/reference/ (docs and map side by side) rather than inside internal/?
3. Per-mode descriptions (`in.<mode>`), or one summary per action?
4. Help panel: every row, grouped by section (as now), or only what the current mode can press (which-key style), with a key to show all?
5. Row keys move from the daemon to the client keymap (the wire change in 6)?
6. One key per entry, with the multi-key strings dropped?
7. zR / zM for expand-all? z is unbound today, so it becomes a prefix layer, as in vim (the lane checks it collides with nothing).
