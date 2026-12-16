# Export an exact reply to a document

```sh
figaro show <id>:<turn> --exact > reply.md
git add reply.md && git commit -m "Keep turn <turn> of <id> as written" && git rev-parse HEAD
```

If another writer holds the repository's index lock, wait and retry; never
delete it. Link the file at that full commit hash, not at a branch. If the
turn has several prose blocks, `show` lists their `<turn>.<block>` addresses
and prints nothing: pick one with `figaro show <id>:<turn>.<block> --exact`.
