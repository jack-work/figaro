# Export an exact reply to a document

Use raw `figaro show -j`, not a rendered terminal, ANSI transcript or model
recollection. This recipe preserves the UTF-8 bytes of one output prose node's
`markdown` field, including its trailing newlines. It does not reconstruct the
provider's original message: the read projection can normalize content (for
example, trimming terminal newlines before producing `markdown`).

## Select a turn, then validate the reply

Use a private scratch directory. Replace the synthetic id and turn below with
the intended figaro and the `turn` value found in the first JSON file. Inspect
`inquiry` and the output nodes to identify the exchange. `-n 10` searches only
the tail; use `--before T -n 10` for older turns. A turn id is not an LT.
Node `id`, `src` and `lts` are provenance, not the turn selector.

```sh
set -eu
umask 077
work=$(mktemp -d)
aria=0123456789abcdef0123456789abcdef
figaro show "$aria" -n 10 -j > "$work/candidates.json"
```

Read the JSON, then select the actual turn number. Do not combine `-j` with
`-v` or `-l`, which take the raw IR path instead. Do not use `--max-bytes`.
Wait for the selected turn to finish: this recipe refuses an unsealed turn.

```sh
turn=7
figaro show "$aria" --from "$turn" --to "$turn" -j > "$work/turn.json"
figaro show "$aria" --before "$((turn + 1))" --last 1 -j > "$work/turn.full.json"
```

**The independent backward read is required.** Bounded forward reads can stop
inside a byte-paged turn yet still report `from=0`, `sealed=true` and no clipping
flags. Those fields alone are not a completeness proof. The backward selector
walks from just after the target until an older turn or the history head,
reassembling all target nodes. Validate that it selected the same turn, then
compare the complete turn parts, including every node in order, before writing
anything. If the reads disagree, stop: do not export the short result, pick its
first prose, or bypass the comparison. This recipe refuses such a turn rather
than claiming a partial reply is complete.

Save the following block as `$work/extract.py`. It requires exactly one whole
selected turn with the requested id. By default it requires exactly one
**output prose** node: zero or multiple matches fail before creating the
destination. Multiple prose nodes can be progress reports plus an answer:
never silently select the first. To export one of several, inspect every node
and explicitly select its zero-based ordinal in the complete `nodes` array as
the optional final argument. It must be an output prose node. A join would
introduce separators and would not be a byte-verbatim single-node export; this
recipe does not join.

```python
import json
from pathlib import Path
import sys

source, confirmation, requested, destination, *selection = sys.argv[1:]
if len(selection) > 1:
    raise SystemExit("at most one explicit node ordinal")

def selected_turn(path):
    page = json.loads(Path(path).read_bytes())
    parts = page.get("parts", [])
    if not isinstance(parts, list) or len(parts) != 1:
        raise SystemExit("expected exactly one selected turn in each read")
    part = parts[0]
    if type(part.get("turn")) is not int or part["turn"] != int(requested):
        raise SystemExit("wrong selected turn")
    if (part.get("from") != 0 or part.get("clipped_head")
            or part.get("clipped_tail") or part.get("sealed") is not True
            or part.get("live") is not None):
        raise SystemExit("expected a whole, sealed turn")
    return part

part = selected_turn(source)
if part != selected_turn(confirmation):
    raise SystemExit("reads disagree: incomplete or changed turn; no export")
prose = [(ordinal, node) for ordinal, node in enumerate(part.get("nodes", []))
         if node.get("type") == "prose" and node.get("role") == "output"]
if selection:
    ordinal = int(selection[0])
    prose = [(index, node) for index, node in prose if index == ordinal]
if len(prose) != 1:
    raise SystemExit("expected exactly one selected output prose node")
text = prose[0][1].get("markdown", "")
if not isinstance(text, str):
    raise SystemExit("markdown must be a string")
payload = text.encode("utf-8")
with Path(destination).open("xb") as output:
    output.write(payload)
```

```sh
python3 "$work/extract.py" "$work/turn.json" "$work/turn.full.json" "$turn" "$work/reply.exact.md"
```

For an explicitly reviewed `nodes[4]`, instead run the same command with `4`
after the destination. Record that ordinal and why it was selected in the
handoff. The destination then contains that node alone, not the whole reply
or the other prose nodes. The ordinal is not the node's legacy `id` or LT.

The envelope is `parts[]`, not a top-level turn array. `more.before` and
`more.after` describe other history, not truncation of the selected whole turn.
The opening user text is `inquiry`; input prose, steering, thinking and tools
are excluded. An absent `markdown` on the sole prose node means an empty
string. The exclusive file create refuses to overwrite an existing artifact.
Never pass the prose through shell command substitution, which drops trailing
newlines, or `jq -r`, which normally adds a newline. Do not prepend a title,
front matter, provenance or renderer fixes to the exact file.

## Check the target renderer separately

Byte equality does not guarantee visual equivalence. Open a synthetic sample
in the target viewer and check inline and display math, backslashes, code,
Unicode and line breaks. Check its supported delimiter syntax and TeX commands.
Keel's Markdown viewer recognizes `$...$` and `$$...$$`, not `\(...\)` and
`\[...\]`; verify the deployed viewer before claiming math renders. A successful
upload or HTTP status is not a rendering test.

Keep `reply.exact.md` untouched. If needed, produce a separately named
`reply.render-compatible.md` and label it **delimiter-converted derivative,
not exact** in the handoff, alongside the exact artifact. Never silently
substitute the derivative's link for the exact link.

The optional block below, saved as `$work/delimiters.py`, handles only
**reviewed simple prose with intended math delimiters**. It declines code,
indentation, HTML, existing dollar syntax, doubled backslashes, nesting,
unmatched delimiters and whitespace-sensitive inline math. It is not a general
Markdown converter. Literal delimiter examples can be indistinguishable from
math: if intent is ambiguous, stop and leave the exact file alone. Review the
source first; do not remove its refusal checks to force a complex document
through. No equations, whitespace or wording are rewritten.

```python
from pathlib import Path
import re
import sys

source, destination = sys.argv[1:]
original = Path(source).read_bytes()
text = original.decode("utf-8")
if (any(token in text for token in ("`", "~", "$", "\\\\", "<", ">"))
        or any(line.startswith(("    ", "\t")) for line in text.splitlines())):
    raise SystemExit("ambiguous Markdown: convert only reviewed simple prose")
tokens = list(re.finditer(r"\\[()\[\]]", text))
replacements = {r"\(": "$", r"\)": "$", r"\[": "$$", r"\]": "$$"}
expected = None
start = 0
pieces = []
counts = {"inline": 0, "display": 0}
for token in tokens:
    delimiter = token.group()
    segment = text[start:token.start()]
    if expected is None:
        if "\\" in segment or delimiter not in (r"\(", r"\["):
            raise SystemExit("literal or unmatched delimiter")
        expected = r"\)" if delimiter == r"\(" else r"\]"
    else:
        if delimiter != expected or not segment.strip():
            raise SystemExit("nested, mismatched or empty math")
        if expected == r"\)":
            after = text[token.end():token.end() + 1]
            if (segment != segment.strip() or "\n" in segment or "\r" in segment
                    or (after and after in "0123456789")):
                raise SystemExit("inline math incompatible with target")
        counts["inline" if expected == r"\)" else "display"] += 1
        expected = None
    pieces.extend((segment, replacements[delimiter]))
    start = token.end()
if expected is not None or "\\" in text[start:] or not sum(counts.values()):
    raise SystemExit("unmatched delimiter, literal escape or no math")
pieces.append(text[start:])
derivative = "".join(pieces).encode("utf-8")
if Path(source).resolve() == Path(destination).resolve():
    raise SystemExit("derivative must have a separate path")
with Path(destination).open("xb") as output:
    output.write(derivative)
if Path(source).read_bytes() != original:
    raise SystemExit("source changed during conversion")
print(counts)
```

```sh
python3 "$work/delimiters.py" "$work/reply.exact.md" "$work/reply.render-compatible.md"
```

Check the reported **matched pair** counts against the reviewed source: one
inline pair becomes two single dollars, one display pair becomes two double
dollars. Diff both files: only delimiter tokens may differ. Preview the
derivative in the target viewer and verify the equations themselves. The
script's refusal checks and pair counts do not certify arbitrary Markdown,
TeX support or browser rendering. Publish a derivative only after that check.

## Commit only the exact artifact and publish an immutable link

For a captains-log instance, follow its local skill for entry layout and
indexing. An exact artifact is not a new authored report: keep headers,
attribution, tags and commentary outside it. These commands use a synthetic
path under the instance. Use a fresh path and adjust the date. Do not run
`git add .`, `git commit -a` or a repository-wide snapshot in a shared log.

```sh
set -eu
log="$HOME/.captains-log"
path=2026/01/02/reply.exact.md
mkdir -p "$log/2026/01/02"
python3 - "$work/reply.exact.md" "$log/$path" <<'PY'
from pathlib import Path
import sys
payload = Path(sys.argv[1]).read_bytes()
with Path(sys.argv[2]).open("xb") as output:
    output.write(payload)
PY
cmp "$work/reply.exact.md" "$log/$path"
git -C "$log" add -- "$path"
git -C "$log" commit -m "Preserve the selected reply without transcription" -- "$path"
```

Stop on any error. Wait and retry if another writer owns the Git index lock;
never delete it. Both `add` and `commit` name only the exported file, so
unrelated staged work stays out of the commit. Review the commit's paths,
confirm the committed blob's bytes, then push to the log's configured Keel
remote (`origin` in this example). Confirm the remote branch contains the exact
commit before calling the artifact published.

```sh
rev=$(git -C "$log" log -1 --format=%H -- "$path")
test "$(git -C "$log" diff-tree --no-commit-id --name-only -r "$rev")" = "$path"
git -C "$log" show "$rev:$path" > "$work/committed.md"
cmp "$work/reply.exact.md" "$work/committed.md"
branch=$(git -C "$log" branch --show-current)
test -n "$branch"
git -C "$log" merge-base --is-ancestor "$rev" HEAD
git -C "$log" push origin "HEAD:refs/heads/$branch"
git -C "$log" fetch origin "$branch"
git -C "$log" merge-base --is-ancestor "$rev" FETCH_HEAD
(cd "$log" && kc link "$path" --rev "$rev" --view code)
```

`kc link` prints a URL, it does not publish or verify one. Open the returned
blob link with the intended reader's access and verify its content before
sending it. The full commit hash pins an immutable blob; `HEAD` or a branch
name in a viewer URL is mutable. Give the exact artifact's link first, with
figaro id, turn id and selection policy as separate provenance. If a reviewed
derivative is also published, commit it separately with the same explicit
pathspec discipline and send a second, clearly labelled immutable link.
