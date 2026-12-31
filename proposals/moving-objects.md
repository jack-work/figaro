# One way to move forms and figaros, without locks

This replaces the proposals of #393 and #395. Kept from them: copying ahead while the object is in use, an epoch per owner, and that a lone form can move. Dropped: `place.lock` with its deadline, and a second mechanism beside `figaro move`.

## The object
A form, with or without a transcript. A figaro is a form that has one. So there is one kind of thing to move, to sync and to collect, and one framework.

An object is some logs (its form, its transcript) cut into **pieces**. A piece covers a run of records and is named by what it holds:

`<object>/<log>/<epoch>/<first record>`

The **epoch** counts owners. Only the owner of an epoch writes under its number, so two machines never write the same name, and the store in the middle needs no locks and no conditional writes.

## Moving, without a lock
The form has one writer already, and that is enough. The handover is an ordinary write by it.

1. **Follow.** B copies the pieces from A, or from the blob store, while A goes on. Then it follows the newest records.
2. **B says: I hold everything up to record N.**
3. **A writes the handover**: "epoch 8 belongs to B, from record N+1". It is a conditional write: it lands only if the log still ends at N. Did somebody write in between, it is refused, B fetches what is new, and A tries again. Each round has less to fetch.
4. From that record on A takes no write for this object. It passes each one to B. B writes under epoch 8 once it holds the handover.

Nobody holds a lock, nothing runs out, and at every record there is exactly one owner. A figaro takes the handover as one more message in its queue, so it comes between two turns, and what waits behind it is answered by B.

**What it costs.** If B dies between 3 and 4, the object waits until B is back. It can not be taken back in silence, for A can not know whether B has already written. The owner may order it: A opens epoch 9, and should B come back with records of epoch 8, they become a fork. A lock with a deadline does not avoid that choice, it only makes it by the clock.

## History is not overwritten
- B compares heads first. What both have in common stays, only what is missing is fetched, so moving back is a catch-up.
- Records on one side that the other's owner never had become a fork, with a note.
- A fork needs its ancestors only up to its fork point. These pieces come along once and are shared by all forks; the ancestor itself is not awake there.
- Translations for a model are not moved. They are made again.

## Sync in the background
At a slow pace, and after a turn that ends, the owner uploads the pieces the store lacks. Finished pieces go once. Only the newest is written again. A move is then a catch-up of a few records, also when A is off, up to the last sync.

The store behind it is four calls: put, get, list, delete. One driver for S3 and everything that speaks it, one for Azure Blob. What a node uploads can be encrypted before it leaves.

## Compaction
Today only a form's log can be cut (`[store] gc`): old records go, and a checkpoint holds the state at that point. The transcript is never cut.
- A checkpoint is to carry the version and the hash of the state there. Two copies agree if version and hash agree, whatever their bytes.
- The copy that was cut further wins. The owner uploads it over the older one.
- A node that still has the uncut pieces reads them correctly. When it sees the newer checkpoint it checks the hash against its own state, takes it, and drops its old pieces. It can also cut them itself: the same cut gives the same bytes.
- Different hashes at one version are a fault: nothing is dropped, one side becomes a fork, and it is said aloud.

## `figaro gc`
`figaro gc [<id>...] [--dry-run]` compares the disk, the store and the owner's head, for everything or for some: upload what is missing, take the more compacted copy, fetch what a fork lacks, delete what a newer piece replaces. The background sync is the same code on a timer. A replaced piece leaves the store only when the piece that covers it has been read back, and a day later; who meets a missing name lists again.

## Steps
1. One object moves alone, a form or a figaro, with the handover write. No refusal because a turn runs: the handover waits its turn.
2. Pieces, heads and the S3 driver; `figaro gc <id>`.
3. The timer, the Azure driver, compaction and healing.

Each step is shown with three daemons: a cut at every stage, a node that dies, a node that comes back late; never two owners, no record lost or twice.

## Open
- Today a segment may grow to 64 MB, so the "newest piece" is often the whole log (median 27 KB, one in ten above 1.3 MB). Step 2 closes a piece much earlier.
- Whether a handover may also come between two rounds of one long turn. First between turns.
