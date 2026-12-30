# Keys: layers, actions, and keys.toml

Read this when you want to move a key in the pager, add a chord of your own,
or understand why a key does what it does in one mode and something else in
another. `figaro keys` prints the map in force; this page explains its shape.
The shipped map is [keymap.toml](keymap.toml), embedded in the binary: layers in
precedence order, each with its modes and its `keys` and `do` entries, then one
`[action.<name>]` table per action (its `summary`, and `in.<mode>` where the
action reads differently by mode) and the `[[section]]` list the help panel
is built from.

## The model, in three words

**Action.** A verb with a meaning in some modes. `down` is a line in the
transcript, the cursor in visual mode, a line of the draft in the composer and
the selection in a list. `cancel` is what Esc means in nine modes. `figaro keys
actions` lists every verb and the modes it means something in.

**Layer.** A set of `keys -> action` over a set of modes. `motions` binds `j`
to `down` once, for the transcript, visual, the composer and lists.

**Precedence.** Layers are ordered, highest first, and the first layer that
binds a key in a mode wins. A binding claims its key only in the modes where
its action means something: `motions` binds `h` to `left`, which the transcript
has no use for, so the transcript's `h` (help) shows through from below.

A **prefix** layer is read by the key after the one that arms it. `g` arms
the `g` layer (so `gg` is `top`), `f` arms `fork`, `c` arms `comment`, Space
arms `leader`. Any key the prefix does not bind is itself, and spends the
prefix.

## A number before a key

In the pager a number typed before a motion repeats it: `10k` is ten lines up,
`3d` three half pages, `10bk` ten of your messages back. The number stands at
the right of the bar until a key takes it, and Esc drops it. 999 is the most.
The actions table marks the actions that take one; every other key ignores it.
A motion that needs history the pager has not read yet reads on until the count
is done or the history ends, and any key stops it. A selection, a visual cursor
and a search stay within what is loaded once they have found something there.

A number belongs to the transcript, a pit, visual mode and the composer's normal
mode. A digit you bind yourself keeps its meaning and starts no number. `0`
starts none either: alone it is `line-start`.

## Modes

| Mode | When |
|---|---|
| `incipit` | streaming inline; the pager is not up |
| `transcript` | the pager, nothing else open |
| `visual` | `v` / `V`: a cursor or a highlight is up |
| `list` | a pit with rows is open and has the keys |
| `pit` | any pit (`list` included), and the glance pits that are not lists |
| `command` | the `:` line |
| `search` | the `/` box |
| `composer` | the `>` drawer in normal mode (`✎`) |
| `confirm` | a y/n question is up |

`pager` is every mode with the pager up; `all` is every mode.

`figaro listen` (and bare `figaro` at a terminal) and `figaro replay` never stream inline: they open in
`transcript` and stay in the pager until they end. There `^T` and `^L`
(`open-transcript`) do nothing, `q` (`leave`) with no pit open ends the session, and
`Esc` (`cancel`) only cancels what is open.

A figaro with no messages opens on a landing page: the figaro mark (a smaller
one in a smaller pane, none when even that will not fit), the version, and
the first commands to type. The first message replaces it. The compose row
names the key bound to send in the composer, and drops the hint when that
key is unbound. `:login` heads the list.

## keys.toml

Beside `config.toml`, read once when figaro starts. Three shapes:

- `[bind.<layer>]` rebinds inside a shipped layer; `key = ""` unbinds it there,
  and nothing below shows through.
- `[bind.user]` is the user layer: above every other, in every mode. `figaro
  keys bind` writes here.
- `[layer.<name>]` declares a layer of your own: `modes`, an optional `above =
  "<layer>"`, `prefix = true` to arm it from a key, and its bindings under
  `[layer.<name>.bind]`. Arm a prefix with `key = "prefix:<name>"`.

[keys.example.toml](keys.example.toml) shows all three as working recipes, and
`figaro keys init` writes it to your config directory as a start. Every recipe
in it is a test: if one stops doing what its comment says, the build fails.

A value that starts with `:` is a **command binding**: the rest is a command
line, run as if typed at `:` on the figaro on screen, and its one-line answer
lands in the status bar. It works with the pager up and inline (incipit), and
never in the `:` line, the `/` box or a y/n question. `M-e =
":toggle system.methods.enabled"` turns the reasoning-effort method off and
on again ([methods.md](methods.md)).

A value that starts with `!` is a **program binding**, for visual mode: the
rest is a program and its arguments, run in the terminal in place of the
pager, which comes back when it ends. It gets the highlighted text, or the
word under the cursor, in the variable `FIGARO_SELECTION` and wherever its
arguments say `{}`. No shell reads the line, so the text is always text. A
text may begin with `-`: put `--` before `{}`, or read the variable. `M-l =
"!nvim -c LogFind"` opens a finder on the word you point at.

Keys are spelled as the help panel prints them: `j`, `^D`, `M-y`, `Tab`, `Esc`,
`Enter`, `Space`, `Up`, `PgDn`, `Home`. `^X` claims both encodings a terminal
may send (the control byte and its CSI-u report). One key per binding: bind
`j` and `Down` on two lines; a key written with a space in it is refused. Two exact spellings exist for the
rare case that needs one encoding only: `0x0e` is the raw byte, `csi:^N` the
CSI-u report alone.

## The verbs

```sh
figaro keys init                     # write keys.example.toml as your keys.toml
figaro keys                          # every layer, its modes and bindings
figaro keys actions                  # every verb, where it means something, what it does
figaro keys effective [mode]         # what each key does in a mode, after precedence
figaro keys describe ^N [mode]       # one key: its action, its layer, what follows a prefix
figaro keys -j                       # layers, or any verb above, as one line of JSON
figaro keys bind J half-down         # user layer
figaro keys bind w status-pit leader # into a named layer
figaro keys unbind d motions
figaro keys reset [J [user]]         # forget one of yours, or all of them
figaro doctor keys                   # what the file asked that figaro refused
```

`bind` and `unbind` refuse before they write. A binding that does not take
effect says so on stderr at startup, as a line in the help pit, and in `doctor
keys`, which exits nonzero.

The `more` action controls transcript metadata and status details together.
A custom binding naming `bar-verbose` must name `more` instead. At upgrade,
replace that action value in `keys.toml`, or run `figaro keys bind <key>
more <layer>` for each affected binding. `figaro doctor keys` checks the
result. Text editors keep literal `m`; custom bindings for `more` belong in
reading modes.

## Actions on the : line

Every action is also a `:` command in the pager: `:studies`, `:half-down`,
`:branch-open`. It does what its key does in the mode the pager is in, and says
so on the bar when it means nothing there. An action that takes a count says so
in the actions table below: `:studies 3` opens the third tab, `:sort-by-key 2`
climbs two levels, `:half-down 3` goes down three half pages. `:typed-next` and
`:typed-prev` take a sender there instead. Tab completes the names. These are pager commands only: they
are not in `figaro help` and the CLI does not know them.

An action never shares a word with a verb or an alias (a test fails on it), so
a name on the `:` line means one thing. Where a verb already had the obvious
name the action carries a suffix: `attend-row`, `list-pit`, `send-draft`,
`open-transcript`, `hop-back`.

## What is refused

- `^C`, in every layer: it is the guaranteed way out.
- In the `:` line and the `/` box: Enter, Esc, and any printable character an
  action would take from the text.
- A prefix arming another prefix.
- An action that means nothing in any mode its layer covers.

## The topology pit

`l` runs `:ls`: hierarchy only, with forks directly under each figaro.
`L` runs `:ls --more`: the full form tree, including `forks` and each
figaro's other keys. Both open on the attended figaro, expanded, and keep
its mantra beside its handle. Enter attends, `x` kills after confirmation,
`y` copies the handle, and `M-y` copies the id.

Pager `:ls` accepts `-H`, `-a`, `-n N`, `/`, a handle or id, and relative
scopes such as `^2`. Each composes with `--more`. `-g` includes null and
outfit anchors and requires the daemon's `@arias-global` form. The pager
has no JSON stdout view: `-j` is a shell command option, not a pager flag.
Explicit `:troupe` still opens at the topology root.

## The help pit

Built from the action summaries and sections in the keymap file, with the live
keys: a key you moved shows where it is now, and an action you unbound
everywhere disappears. It lists what the mode you opened it from can press;
`*` in the pit lists every key, and again narrows it. A binding of your own to
a `:` command appears under "Commands you bound".

## The shipped layers

Highest first. Generated from the defaults; `figaro keys` prints the same with
your changes applied.

<!-- generated: layers -->
| Layer | Modes | Bindings |
|---|---|---|
| confirm | confirm | `y` answer-yes · `Y` answer-yes · `n` answer-no · `N` answer-no · `Esc` cancel |
| search | search | `Enter` activate · `0x0a` activate · `Esc` cancel · `Backspace` backspace · `^H` backspace · `^N` search-hit-next · `^P` search-hit-prev · `Tab` search-flat |
| command | command | `Enter` activate · `0x0a` activate · `Esc` cancel · `M-Enter` accept-snap · `^A` cmd-home · `^E` cmd-end · `^B` cmd-left · `^F` cmd-right · `M-b` cmd-word-left · `M-f` cmd-word-right · `^L` cmd-redraw · `^D` cmd-delete · `^T` cmd-transpose · `M-t` cmd-transpose-word · `M-u` cmd-upcase · `M-l` cmd-downcase · `M-c` cmd-capitalize · `^K` cmd-kill-to-end · `^U` cmd-kill-to-start · `^W` cmd-kill-word · `M-d` cmd-kill-word-forward · `M-DEL` cmd-kill-word-alpha · `M-\` cmd-delete-space · `^Y` cmd-yank · `M-y` cmd-yank-pop · `^P` cmd-history-prev · `Up` cmd-history-prev · `^N` cmd-history-next · `Down` cmd-history-next · `M-<` cmd-history-first · `M->` cmd-history-last · `^R` cmd-search-prev · `^S` cmd-search-next · `M-p` cmd-prefix-prev · `M-n` cmd-prefix-next · `M-.` cmd-yank-last-arg · `M-_` cmd-yank-last-arg · `^_` cmd-undo · `M-r` cmd-revert · `^G` cmd-abort · `^C` cmd-abort · `Tab` cmd-complete · `^V` cmd-paste · `M-?` cmd-list-completions · `M-*` cmd-insert-completions · `Backspace` backspace · `^H` backspace · `Home` cmd-home · `End` cmd-end · `Left` cmd-left · `Right` cmd-right |
| composer | composer | `i` insert · `a` insert-after · `I` insert-home · `A` insert-end · `h` left · `Home` line-start · `End` line-end · `v` mark-char · `V` mark-line · `/` search · `?` search-back · `n` find-next · `N` find-prev · `F` fullscreen · `:` command · `Esc` cancel · `M-Enter` send-draft · `^S` send-draft |
| visual | visual | `Esc` cancel · `Enter` activate · `0x0a` activate · `a` attend-row · `M-Enter` open-path · `Y` yank-coordinate · `H` screen-top · `M` screen-middle · `L` screen-bottom · `n` find-next · `N` find-prev |
| help | list | `*` help-all |
| pit | pit,list | `a` attend-row · `Enter` activate · `0x0a` activate · `l` branch-open · `h` branch-close · `Right` right · `Left` left · `Esc` cancel · `x` delete · `X` delete-now · `n` find-next · `N` find-prev · `f` notifications-filter |
| list | list | `e` scroll-down · `^E` scroll-down · `^Y` scroll-up · `>` send-to · `A` show-state · `F` fullscreen · `z` prefix:z · `:` command · `o` sort-by-key · `O` sort-reset · `r` restore · `c` change-value · `0x0e` down · `0x10` up |
| transcript | transcript | `f` prefix:fork · `c` prefix:comment · `b` prefix:boss · `a` attend-row · `^` attend-parent · `^O` hop-back · `Tab` hop-forward · `Enter` activate · `0x0a` activate · `e` toggle-bodies · `Esc` cancel · `x` delete · `0x0e` select-next · `0x10` select-prev · `n` find-next · `N` find-prev |
| pager | transcript,pit,list | `M-n` question-next · `M-p` question-prev · `s` sticky · `D` decisions · `Space` prefix:leader · `l` list-pit · `L` list-home · `K` list-forms · `M-l` recent-pit · `H` hang-up · `S` form-pit · `R` studies · `r` prefix:r · `T` focus · `p` pinned · `h` help-pit · `!` status-pit · `Q` queue-pit |
| reading | transcript,pit,visual,list | `q` leave · `m` more · `/` search · `?` search-back |
| conversation | transcript,visual | `v` mark-char · `V` mark-line · `X` hang-up-drop · `:` command · `>` compose · `o` open-editor |
| clipboard | incipit,transcript,pit,visual,composer,list | `y` yank · `M-y` yank-id |
| motions | transcript,visual,composer,list | `j` down · `k` up · `d` half-down · `u` half-up · `G` bottom · `g` prefix:g · `Down` down · `Up` up · `PgDn` half-down · `PgUp` half-up · `Home` top · `End` bottom · `h` left · `Left` left · `l` right · `Right` right · `w` word-next · `b` word-prev · `e` word-end · `0` line-start · `^` line-first · `$` line-end · `{` para-prev · `}` para-next |
| session | all | `^C` interrupt · `^D` detach · `^L` open-transcript · `^T` open-transcript · `csi:^N` select-next-extend · `csi:^P` select-prev-extend |
| g (prefix) | transcript,visual,composer,list | `g` top |
| fork (prefix) | transcript | `j` fork-next · `Down` fork-next · `k` fork-prev · `Up` fork-prev · `Esc` clear-note |
| boss (prefix) | transcript | `j` typed-next · `Down` typed-next · `k` typed-prev · `Up` typed-prev · `Esc` clear-note |
| comment (prefix) | transcript | `j` comment-next · `Down` comment-next · `k` comment-prev · `Up` comment-prev · `Esc` clear-note |
| z (prefix) | list | `R` branch-open-all · `M` branch-close-all |
| r (prefix) | transcript,pit,list | `1` study-1 · `2` study-2 · `3` study-3 · `4` study-4 · `5` study-5 · `6` study-6 · `7` study-7 · `8` study-8 · `9` study-9 · `0` study-0 |
| leader (prefix) | transcript,pit,list | `n` notifications-pit |
<!-- end: layers -->

## The actions

<!-- generated: actions -->
| Action | Means something in | What it does |
|---|---|---|
| `interrupt` | all | exit by interrupt; stops the turn |
| `detach` | all | exit; keeps the turn running |
| `open-transcript` | all | open the transcript (stays open until you close it) |
| `more` | transcript,pit,visual,list | more: names, addresses, state, model, last interaction |
| `select-next-extend` | all | travel to the next question where the terminal reports ^N apart (CSI-u); Alt extends a selection · takes a count |
| `select-prev-extend` | all | travel to the previous question where the terminal reports ^P apart (CSI-u); Alt extends a selection · takes a count |
| `leave` | transcript,pit,visual,list | close the pit; with none open, exit (the turn keeps running) |
| `question-next` | transcript,pit,list | travel to the next question · takes a count |
| `question-prev` | transcript,pit,list | travel to the previous question · takes a count |
| `typed-next` | transcript | travel to the next message you typed, or the next from the sender named after it · takes a count |
| `typed-prev` | transcript | travel to the previous message you typed, or the previous from the sender named after it · takes a count |
| `sticky` | transcript,pit,list | pin the question of the turn you are inside |
| `yank` | incipit,transcript,pit,visual,composer,list | copy the selection, else the aria's name |
| `yank-id` | incipit,transcript,pit,visual,composer,list | copy the aria's full id |
| `yank-coordinate` | visual | copy the selection's coordinate (<lt.block:a-b>!) |
| `hang-up` | transcript,pit,list | hang up: stop the turn, keep listening |
| `hang-up-drop` | transcript,visual | hang up and drop queued messages (printed on exit) |
| `down` | transcript,visual,composer,list | one line down · takes a count |
| `up` | transcript,visual,composer,list | one line up · takes a count |
| `half-down` | transcript,visual,list | half a page down · takes a count |
| `half-up` | transcript,visual,list | half a page up · takes a count |
| `top` | transcript,visual,composer,list | jump to the top |
| `bottom` | transcript,visual,composer,list | jump to the bottom |
| `left` | visual,composer,list | move left · takes a count |
| `branch-open` | list | open the branch under the cursor |
| `branch-close` | list | close the branch, or go up to its parent |
| `sort-by-key` | list | sort the entries of the object above the cursor by the key under it; again for descending, a count climbs · takes a count |
| `sort-reset` | list | restore the order of the object above the cursor · takes a count |
| `branch-open-all` | list | open every branch of the form |
| `branch-close-all` | list | close every branch of the form |
| `right` | visual,composer,list | move right · takes a count |
| `word-next` | visual,composer | next word · takes a count |
| `word-prev` | visual,composer | previous word · takes a count |
| `word-end` | visual,composer | end of the word · takes a count |
| `line-start` | visual,composer | start of the line |
| `line-first` | visual,composer | first non-blank of the line |
| `line-end` | visual,composer | end of the line |
| `para-prev` | visual,composer | previous blank line · takes a count |
| `para-next` | visual,composer | next blank line · takes a count |
| `screen-top` | visual | cursor to the top of the screen |
| `screen-middle` | visual | cursor to the middle of the screen |
| `screen-bottom` | visual | cursor to the bottom of the screen |
| `search` | transcript,pit,visual,composer,list | search forward (in a pit, its rows) |
| `search-back` | transcript,pit,visual,composer,list | search backward (in a pit, its rows) |
| `find-next` | transcript,pit,visual,composer,list | next match, with the cursor on it · takes a count |
| `find-prev` | transcript,pit,visual,composer,list | previous match, with the cursor on it · takes a count |
| `activate` | transcript,search,command,pit,visual,list | the row's own action; open tool bodies, quoted passages and form deltas |
| `cancel` | transcript,search,command,pit,visual,confirm,composer,list | clear the selection, close the panel, or leave the mode |
| `answer-yes` | confirm | answer yes |
| `answer-no` | confirm | answer no |
| `search-hit-next` | search | next match, wrapping; a form's best first |
| `search-hit-prev` | search | previous match, wrapping |
| `search-flat` | search | matches as a ranked list of paths, or back to the tree |
| `backspace` | search,command | delete the character before the cursor |
| `attend-row` | transcript,pit,visual,list | attend the selected figaro, or the fork point's |
| `open-editor` | transcript,visual | open the selected messages, or the highlight, in your editor; quitting it comes back here |
| `open-path` | visual | open the highlighted path in your editor, at its line |
| `attend-parent` | transcript | attend the parent of the attended figaro |
| `hop-back` | transcript | back through the figaros this shell attended (:back) |
| `hop-forward` | transcript | forward through the figaros this shell attended (:forward) |
| `fork-next` | transcript | next fork point · takes a count |
| `fork-prev` | transcript | previous fork point · takes a count |
| `comment-next` | transcript | next comment · takes a count |
| `comment-prev` | transcript | previous comment · takes a count |
| `clear-note` | transcript | clear the note on the bar |
| `notifications-pit` | transcript,pit,list | notifications: what figaro said, and what went wrong |
| `command` | transcript,visual,composer,list | command line: any figaro verb, or a coordinate (:12, :12.3, :0) |
| `compose` | transcript,visual | the composer: type or paste a prompt, newlines and quotes intact (in v it quotes the highlight) |
| `help-pit` | transcript,pit,list | this help |
| `help-all` | list | show every key, or only this mode's |
| `status-pit` | transcript,pit,list | figaro status panel |
| `queue-pit` | transcript,pit,list | queued prompts panel; with nothing queued it says so on the bar and opens nothing |
| `decisions` | transcript,pit,list | the last decision (a ?? draft or :decide) in the pit; with none yet it says so on the bar |
| `list-pit` | transcript,pit,list | figaros under the attended one (:ls) |
| `list-home` | transcript,pit,list | the full topology (:ls --more) |
| `list-forms` | transcript,pit,list | the forms in the forest, figaros collapsed |
| `recent-pit` | transcript,pit,list | every figaro, most recently active first |
| `form-pit` | transcript,pit,list | the form (state) in the pit |
| `studies` | transcript,pit,list | the forms this figaro studies, as tabs in a pit; again closes it (:studies n opens tab n) · takes a count |
| `study-1` | transcript,pit,list | open the studies pit on tab 1 |
| `study-2` | transcript,pit,list | open the studies pit on tab 2 |
| `study-3` | transcript,pit,list | open the studies pit on tab 3 |
| `study-4` | transcript,pit,list | open the studies pit on tab 4 |
| `study-5` | transcript,pit,list | open the studies pit on tab 5 |
| `study-6` | transcript,pit,list | open the studies pit on tab 6 |
| `study-7` | transcript,pit,list | open the studies pit on tab 7 |
| `study-8` | transcript,pit,list | open the studies pit on tab 8 |
| `study-9` | transcript,pit,list | open the studies pit on tab 9 |
| `study-0` | transcript,pit,list | open the studies pit on tab 0 |
| `focus` | transcript,pit,list | read the conversation without closing the pit (again to go back) |
| `pinned` | transcript,pit,list | expand the pinned question: j/k page it, F fullscreen, T reads on below it, Esc folds it |
| `delete` | transcript,pit,list | drop the selected row, or delete the comment thread, asking first |
| `delete-now` | pit,list | drop the selected row at once |
| `select-next` | transcript | select the next node (each form delta is one) · takes a count |
| `select-prev` | transcript | select the previous node · takes a count |
| `toggle-bodies` | transcript | open the tool bodies within the selection |
| `mark-char` | transcript,visual,composer | visual mode: a cursor; again to mark by character |
| `mark-line` | transcript,visual,composer | mark by line |
| `insert` | composer | insert mode |
| `insert-after` | composer | insert after the cursor |
| `insert-home` | composer | insert at the start of the line |
| `insert-end` | composer | insert at the end of the line |
| `fullscreen` | composer,list | take the pane for the draft or the list |
| `scroll-down` | list | scroll down a line; the selection stays · takes a count |
| `scroll-up` | list | scroll up a line; the selection stays · takes a count |
| `send-draft` | composer | send the draft (M-Enter where the terminal does not eat it; Windows claims it) |
| `send-to` | list | send a line to the selected figaro or role without attending it |
| `show-state` | list | open the selected figaro's state without attending it |
| `restore` | list | restore the selected reaped figaro |
| `change-value` | list | change the value of the selected row, where the form allows it |
| `notifications-filter` | pit,list | cycle the notifications filter (all, warnings and errors, errors) |
| `accept-snap` | command | submit, leave visual mode, and snap to the live tail |
| `cmd-home` | command | start of the line |
| `cmd-end` | command | end of the line |
| `cmd-left` | command | one character left |
| `cmd-right` | command | one character right |
| `cmd-word-left` | command | one word left |
| `cmd-word-right` | command | one word right |
| `cmd-redraw` | command | redraw the line |
| `cmd-delete` | command | delete the character under the cursor |
| `cmd-transpose` | command | swap the two characters at the cursor |
| `cmd-transpose-word` | command | swap the two words at the cursor |
| `cmd-upcase` | command | uppercase the word |
| `cmd-downcase` | command | lowercase the word |
| `cmd-capitalize` | command | capitalize the word |
| `cmd-kill-to-end` | command | kill to the end of the line |
| `cmd-kill-to-start` | command | kill to the start of the line |
| `cmd-kill-word` | command | kill the word before the cursor |
| `cmd-kill-word-forward` | command | kill the word after the cursor |
| `cmd-kill-word-alpha` | command | kill the alphanumeric word before the cursor |
| `cmd-delete-space` | command | collapse the spaces around the cursor |
| `cmd-yank` | command | paste the last kill |
| `cmd-yank-pop` | command | cycle to an older kill |
| `cmd-history-prev` | command | previous history line |
| `cmd-history-next` | command | next history line |
| `cmd-history-first` | command | oldest history line |
| `cmd-history-last` | command | newest history line |
| `cmd-search-prev` | command | search history backward |
| `cmd-search-next` | command | search history forward |
| `cmd-prefix-prev` | command | previous history line starting with the typed text |
| `cmd-prefix-next` | command | next history line starting with the typed text |
| `cmd-yank-last-arg` | command | insert the last argument of the previous line |
| `cmd-undo` | command | undo the last edit |
| `cmd-revert` | command | revert the line to what it was |
| `cmd-abort` | command | abandon the line, close the box |
| `cmd-complete` | command | complete the verb, an id, or a flag |
| `cmd-paste` | command | paste the clipboard |
| `cmd-list-completions` | command | list the completions |
| `cmd-insert-completions` | command | insert every completion |
<!-- end: actions -->
