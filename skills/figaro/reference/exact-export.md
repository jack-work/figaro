# Export an exact reply to a document

```sh
figaro show <id>:<turn> --exact > reply.md.part && test -s reply.md.part && mv reply.md.part reply.md &&
git add -- reply.md && git commit -m "Keep turn <turn> of <id> as written" -- reply.md && git rev-parse HEAD
```

The chain stops before the commit if show fails or writes nothing, and then
`rm -f reply.md.part`: `reply.md` only ever holds a whole export. The commit
takes only `reply.md`. If another writer holds the repository's index lock,
wait and retry; never delete it. Link the file at that full commit hash, not
at a branch. The file holds the block exactly as the log stores it, trailing
newlines included. If the turn has several prose
blocks, `show` lists their `<turn>.<block>` addresses and prints nothing:
pick one with `figaro show <id>:<turn>.<block> --exact`.
