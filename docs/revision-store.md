# Revision store

Documents (`docs`), designs (`design`), boards (`board`), notebooks
(`notebook`) and sheets (`sheet`) follow the Revision model of
[content-models.md](spec/content-models.md): no Draft or user versions, every
edit unit becomes a whole-flat revision, with revision and pin quotas and
rollback. This page describes the store that holds those revisions for all
five types. It is owned by `internal/core` (`design.go`, `docsrev.go`,
`board.go`, `notebook*.go`, `sheet*.go`) with tables in
`internal/store/content.go`, `internal/store/board.go`,
`internal/store/notebook.go` and `internal/store/sheet.go`.

- A **design** writes the store directly: its current files ("head") and its
  open edit groups live here, and every write commits a revision here.
- A **document** keeps its live text in its docs worker. The worker records
  each revision boundary in an outbox in the same database transaction as the
  change, and the host imports the outbox into this store. The worker side
  (outbox, intents, text restore, host operations) is in
  [the docs app internals](internal/docs-app.md).
- A **board** keeps its current state in its own `board.db`, which the board
  instance in the host process owns. Like a document, it records each
  revision boundary in an outbox and the host imports it ([Boards](#boards)).
- A **notebook** keeps its current state in its own `notebook.db`, owned by
  the notebook instance in the host process, and is imported from an outbox
  the same way ([Notebooks](#notebooks)).
- A **sheet** keeps its current state in its own `sheet.db`, owned by the
  sheet instance in the host process, and is imported from an outbox the
  same way ([Sheets](#sheets)).

All five types also keep internal backing versions under `versions/<n>` (a
design's one-file shell, each docs bundle that ran) so the running instance
has a version to serve. They are not user versions: version tools refuse
these types, and pruning removes their files (the row stays, marked pruned)
except for the live bundle, the newest other one and any bundle an open
preview or a pending activation or rollback approval names.

## Schema

Migration 11 adds the first five tables; migration 12 adds the document
columns and `content_sources` and `content_holds`; migration 18 adds the two
board tables; migration 20 adds `revision_guest_lines`; migration 24 adds
the two notebook tables; migration 30 adds the two sheet tables. Every table
references `flats(slug)` (or `revisions`) with
`ON DELETE CASCADE ON UPDATE CASCADE`, so rename and delete carry the whole
history and nothing in memory needs moving.

| Table | Holds |
| --- | --- |
| `content_state` | One row per Revision-model flat: `type` (`design`, `docs`, `board`, `notebook` or `sheet`), `phase` (`init` or `ready`), `seq` (bumped on every head change), `gen` (flat-wide file generation counter, never reused), `revision_quota` and `pin_quota` (per-flat overrides, NULL = host default), and the document, board, notebook and sheet import cursor `import_store`, `import_seq`. |
| `content_head` | A design's current files: `path`, `hash`, `size`, `gen`. For a board, notebook or sheet, the file list of the last imported revision. |
| `content_groups` | A design's open edit groups, one per editor: `label`, `started_at`, `last_at`. |
| `revisions` | `(flat, number)` with `created_at`, `kind`, `authors` (JSON), `message`, `rollback_of`, `pinned`, `changes` (JSON `{added, changed, removed}` against the previous revision), `files`, `size` and, for documents, `source`. |
| `revision_files` | The files of a revision. For a document only its Markdown documents; its other files are named by `revisions.source`. |
| `content_sources` | `(flat, source, path, hash, size)`: the non-document files of each docs bundle the host started, keyed by its content hash. A bundle without such files has one row with an empty path. |
| `content_holds` | `(flat, op, number)`: the target revision of each document, board, notebook or sheet rollback in progress. |
| `board_imports` | `(flat, store, outbox_seq, op_id, revision)`: the revision each imported board outbox entry became, so a repeated operation id finds its revision. |
| `board_rev_stats` | `(flat, number, added, changed, removed)`: the elements a board revision added, changed and removed. |
| `notebook_imports` | `(flat, store, outbox_seq, op_id, revision)`: the revision each imported notebook outbox entry became. |
| `notebook_rev_pages` | `(flat, revision, page, change, title_before, title_after)`: the pages a notebook revision added, removed or changed, with their titles before and after. |
| `sheet_imports` | `(flat, store, outbox_seq, op_id, revision, calc_date)`: the revision each imported sheet outbox entry became and the calculation date it closed with. Every sheet revision has exactly one row. |
| `sheet_rev_tabs` | `(flat, revision, tab, change, name_before, name_after)`: the tabs a sheet revision added, removed or changed, with their names before and after. |
| `revision_guest_lines` | `(flat, number, path, ranges)`: for each document of a revision that holds text anonymous guests wrote, the 1-based inclusive line ranges of that text as JSON `[[start, end], ...]`, merged and sorted. Documents without guest text have no row. |

`content_state.type` is the durable type marker of a Revision-model flat. A
design has it from the first step of its creation, before its shell is live,
so a racing first save of another type is refused. A document's row (phase
`ready`) is created by its first import. Documents leave `content_head` and
`content_groups` empty: the newest revision references what the head would,
and edit groups live in the worker.

Revision kinds are `created`, `agent`, `person` and `rollback`, plus
`import` for a board data file import or whole-board replacement,
`safe_point` for the revision a board or document records when anyone can
start editing it ([board-public-edit.md](spec/board-public-edit.md),
[docs-public-edit.md](spec/docs-public-edit.md)), and `recovered` for
document text migrated from the retired `flats_docs_conflicts` records. A revision's `files` and `size` count all of
its files, a document's source included.

**Numbers.** The next revision number is `max(number) + 1`, or 1. Retention
never deletes the newest revision, so a number is never reused.
`content_state` keeps no revision counter.

## Blobs

File bytes are content-addressed by SHA-256 under the flat's directory:

```text
flats/<slug>/design/blobs/<hh>/<sha256>      design blobs, mode 0444
flats/<slug>/design/tmp/                     design staging
flats/<slug>/revisions/blobs/<hh>/<sha256>   document, board, notebook and sheet blobs, mode 0444
flats/<slug>/revisions/tmp/                  document, board, notebook and sheet staging
```

Because they live under the flat directory, rename, delete, backups and the
per-flat disk quota cover them unchanged. Storing a blob:

1. Reuse an existing blob with the same hash.
2. Otherwise create any missing `tmp` and `blobs/<hh>` directory, syncing the
   parent after each new entry.
3. Write the bytes to a new file in `tmp/`, `fsync` it and make it read-only.
4. Rename it to `blobs/<hh>/<hash>`, then `fsync` `blobs/<hh>`.

A transaction may reference a hash only after its blob is stored. Blobs never
change once written and are deleted only by the [sweep](#blob-sweep).

## Writes

Every write runs under the flat's lock, the one rename, delete and lifecycle
actions take; writes that change storage also refuse while an unfinished
rename or delete journal names the slug. Each write:

1. stores and syncs its new blobs;
2. runs one transaction on the store's single connection for head, groups,
   revisions and retention;
3. notifies the live instance after the commit.

`commitTx(kind, authors, message, rollbackOf)` turns the current head into the
next revision: it copies the head rows, computes `changes` and truncates the
message to 500 characters. It never closes groups and never runs retention:
each caller decides which groups close and runs `retainTx` afterwards in the
same transaction.

**Design agent write** (`WriteDesign`, one `save_design` call). An absent slug
creates the design, and an untyped flat (created empty, or left by an
interrupted creation) becomes one. An optional `expected_revision` is checked
before any blob is stored and again in the transaction; it is refused with
`conflict` when it is not the latest revision or when people's edits are not
yet a revision. In the transaction:

1. When the head differs from the latest revision, a `person` revision
   crediting every open group keeps the state before the write; then every
   group closes.
2. Apply the files and deletes. A file whose content changes gets a fresh
   value of the flat's generation counter.
3. `commitTx(agent)`, then `retainTx()`.

**Person operation** (`ApplyDesignOp`, from the canvas). The operation's
guards are checked against the head, its new blobs are stored, and the
transaction writes the head, bumps `seq` and opens or extends the editor's
group (keeping `started_at`, updating `last_at`).

**Group closing.** A ticker runs every 5 seconds, and once at startup. A group
is due when its editor has been idle for 30 seconds or the group began 5
minutes ago. For each due group, under the flat lock, a head that differs from
the latest revision becomes a `person` revision crediting every editor with an
open group; then only the due group closes. Other editors keep their groups,
and their later edits go into later revisions.

**Design rollback to R** (`RollbackRevision`), all in one transaction:

1. Load R's file rows; a missing R is `not_found`.
2. Close every group, keeping a differing head as a `person` revision.
3. Replace the head with R's rows. Every restored file gets a fresh
   generation, even when its bytes did not change, so any operation prepared
   before the rollback is refused.
4. `commitTx(rollback, rollbackOf=R)`, then `retainTx()`.

R cannot be deleted before it is copied, and a rollback stores no blob.

**Creating a design** (`CreateDesign`, under the flat lock):

1. Validate the files, create the flat row and store the blobs. A failure
   removes the new row and directory.
2. In one transaction write `content_state` (phase `init`), the head and
   revision 1 (`created`).
3. Save a Draft holding only `flats.json` `{"type":"design","name":...}` and
   make it live at once as an internal version (the shell).
4. Set phase `ready`.

A crash between steps 1 and 2 leaves an untyped flat, which the next
`save_design` adopts. At startup every row still in `init` finishes steps 3
and 4 under its flat lock. No other path writes the shell.

## Quotas and retention

The revision quota is the flat's override, else `system.revision_quota`
(default 100); the pin quota is the override, else `system.pin_quota`
(default 20). Both are counts, 0 means unlimited.

`retainTx` counts the revisions that are neither pinned nor held, the newest
included, and deletes the oldest of them while the count exceeds the revision
quota. It never deletes the newest revision, so a quota of 1 keeps exactly
one. Retention runs:

- in the transaction of every committed design write, group closing and
  rollback, and after every document import that added revisions; in the
  transaction of every board, notebook or sheet import that added revisions;
- after an unpin;
- after a per-flat override changes, for that flat;
- after `system.revision_quota` changes, for every document, design, board,
  notebook and sheet, each under its flat lock, before the settings call
  returns (a board, notebook or sheet imports its outbox first);
- at startup: designs right away, boards, notebooks and sheets after an import,
  documents after their first import.

Pinning while the pin count has reached the pin quota is refused with
`conflict`; Flats never unpins by itself. A lowered pin quota keeps every pin.
A retention pass that deleted revisions starts a blob sweep of that flat.

## Reading

Reads of file bytes (revision files, design snapshots of the head or of a
revision, exports) select their rows and take an in-memory read lease on those
hashes while holding the flat lock, which the sweep also takes. They then release the
lock, read the bytes, and drop the leases when the handler returns, so a zip
export or a revision view is one coherent snapshot and no selected blob is
swept in between. A design's head snapshot reads the head, the latest
revision and `seq` in one transaction. A document revision's file list
expands its source. Lists are newest first, at most 100 per page, with `next`.

A document's history read, pin, quota read or quota change first imports its
outbox (at most every 2 seconds per flat), so it sees recent revisions. A
board's, notebook's or sheet's does the same on every call.

## Documents

### Sources

When a docs version is built on the live data directory, the host stores
that bundle's non-Markdown files as blobs and records them in
`content_sources` under the bundle's content hash, before the worker can name
that source. An outbox entry lists its documents and names everything else by
`source`. A source without rows is rebuilt from a stored, unpruned version or
the Draft with that hash.

### Importing

`importDocsLocked` runs under the flat lock against the running docs
instance, through the worker's host operations:

1. When a cursor exists, acknowledge through `import_seq` first; this repairs
   an acknowledgement a crash lost. An outbox with another store id starts
   from 0: the first import, or a replaced worker database.
2. Read outbox pages after the cursor until the outbox is empty or 64 MiB of
   fetched text is spent.
3. For each entry, fetch each missing document text, check it against its
   hash and store its blob. When the budget runs out, stop: that entry and
   later ones wait for the next call, which finds the blobs already stored.
4. For the entries whose blobs and source are complete, one transaction
   inserts each as the next revision (kind, authors, guest credits, message,
   `rollback_of`, time, documents with their guest line ranges, and source;
   `changes` against the previous revision, both expanded), deletes the hold
   whose id is the entry's `op`, and advances the cursor. Entries the cursor
   already passed are skipped. Then acknowledge. Guest names go to
   `guest_authors` and `guests_more`, apart from `authors`; an entry
   crediting only guests is guest-only. When anyone-can-edit takes effect,
   the import names the worker's `safe_point` entry, and this transaction
   pins it and records it as the safe point if a pin is free.
5. When revisions were added, run retention.

An entry whose source cannot be resolved stops the import with an event; the
worker keeps it and later entries.

### When documents sync and import

- **Saves** (`save_document`, `create_flat {type: docs}`, `flats
  save-document`, the REST document upload): when a docs version runs and
  the save starts a new one, the host first writes an `agent` intent with the
  agent's label and message through the running worker (waking a healthy
  sleeper, see [which callers wake a document](internal/docs-worker-idle.md#callers)).
  A broken or terminating old worker does not prevent repair by changed save:
  missing attribution is recorded as an event. Then the save
  applies, and the host syncs and imports. A save that cannot record (the
  worker refuses or is unreachable after the switch) still succeeded; an
  event says so and the ticker imports later.
- **`update_document`**: the edit carries a label and an op id; after a
  changed edit the host imports, and the result reports the revision when
  that import found the edit's entry.
- **Ticker**: every 15 seconds each running document whose lock is free is
  synced and imported. Import also runs when sync failed, so the worker's
  transport routes drain the backlog while an activation keeps failing. At
  startup already-live documents restore lazily; their worker-dependent migration,
  import and sweep wait for actual use. Awake documents still receive the
  regular refresh. Revision list/get/pin/quota calls do not wake sleepers
  ([callers](internal/docs-worker-idle.md#callers)).

### Document rollback to n

`RollbackRevision` on a document runs under the flat lock with a new op id:

1. **Hold** n: insert a `content_holds` row in one transaction, importing
   first only when n does not exist yet. Retention skips held revisions
   without counting them as pins.
2. Refuse with `invalid` a revision of more than 128 documents (only a
   migrated recovery revision can hold one); its texts stay readable.
3. Sync and import. The document must be running.
4. Stage every document text of n on the worker.
5. When n's documents and non-document files have the paths and source of
   the running version, call `restore`: one worker transaction restores
   every document and records the `rollback` entry. Its deadline is 12
   seconds; when the response is lost, the host asks `op?id=` after the
   deadline whether it committed.
6. Otherwise write a `rollback` intent, rebuild n's bundle from its blobs and
   start it as a new internal version. This path skips the per-flat disk
   quota and the upload-only limit of 4 MiB of Markdown per bundle; every
   file keeps its own limits. The new version's first activation restores
   the texts and records the entry in one transaction, at startup at the
   latest after a crash.
7. Sync and import; the result is the imported rollback revision, or
   `unavailable` when it is recorded but not imported yet.

**Releasing a hold.** Importing the rollback's entry deletes its hold in the
same transaction, so retention can delete n only after the rollback revision
exists. After every sync, each hold that is not in progress in this process
and is not the worker's remaining intent is checked with `op?id=`: an
operation that did not commit is released. A committed rollback keeps its
worker receipt until its entry is imported, so that answer is definitive.

## Blob sweep

Blobs are never deleted inline. A sweep runs every 10 minutes for every
document, design, board, notebook and sheet, and for one flat after a retention pass deleted
revisions. For each flat it:

1. takes the flat lock, refusing (skipping the flat) while a rename or delete
   journal names the slug;
2. for a document: imports first, or accepts an in-memory clean-sleep certificate
   proving the outbox was drained and no child/replacement ran since
   ([clean sleep and retention](internal/docs-worker-idle.md#clean-sleep-and-retention)).
   A certificate is never restored after host restart. Otherwise skips the flat
   when the document is not running, the import failed or entries remain in the outbox, since a
   pending entry may name blobs no revision references yet. It then drops
   sources that no revision names and that are not the running version, an
   unpruned stored version or the Draft;
   for a board: imports its outbox, and skips the flat when the board is not
   running or the import failed. It then reads the hashes `board.db`
   references, every asset row (referenced, kept for deletion undo or
   protected after upload) and every snapshot an unimported entry holds, in
   the board's apply loop;
   for a notebook: likewise imports its outbox and skips the flat when the
   notebook is not running or the import failed, then reads every asset
   hash and every snapshot an unimported entry holds from `notebook.db`;
   for a sheet: likewise imports its outbox and skips the flat when the
   sheet is not running or the import failed, then reads the hashes of the
   newest file list and of every pending entry from `sheet.db`. A sheet
   that was unloaded after its idle time is swept without loading it: its
   outbox was empty at the unload, so its newest file list is
   `content_head`, and entries a reload adds keep their new files as
   snapshots in `sheet.db` until they are imported;
3. runs `PRAGMA wal_checkpoint(FULL)` and skips the flat unless the
   checkpoint completed, so the committed metadata that dropped a reference
   is durable before a blob it referenced is deleted;
4. deletes every blob that is not referenced by `content_head`,
   `revision_files`, `content_sources`, a board's `board.db`, a notebook's
   `notebook.db` or a sheet's `sheet.db`, not leased,
   and older than 10 minutes, so a blob stored for a transaction still in
   flight is never taken. A board upload that reuses an existing blob
   refreshes its modification time, so a sweep that read the references
   before it keeps that blob;
5. deletes `tmp/` entries older than 10 minutes.

The sweep also reclaims blobs left by failed writes and crashes.

## Disk quota

A design write or person operation (a design holds at most 512 files, each
file and each agent write at most `system.upload_max_bytes`) checks the flat directory's size plus its
new unique blob bytes against the per-flat disk quota and is refused with a
validation error. A document save checks the flat directory plus the whole
bundle. A rollback of either type adds no bytes it is charged for and is never
refused for disk quota.

A document's live edits, people's and `update_document`'s, never pass
through the host, so its docs worker checks them, in the transaction that
would commit them and after its writes:

- **Budget.** The host measures the flat directory and installs the quota
  and `other`, the bytes everything but the worker's database file and its
  write-ahead log uses (both skipped in the same directory walk, so a log
  truncated meanwhile cannot make `other` too small), with
  a lifetime of 2 minutes:
  - with every outbox acknowledgement, measured after the acknowledged
    entries' blobs were stored, so their reservations end in the same worker
    transaction as the measurement that includes the blobs arrives;
  - through the `budget` host operation after every import (the ticker,
    every document write and rollback, history reads), before each
    `update_document`, and on every running document before a changed
    `system.disk_quota_bytes` returns.
  A budget after an import also lists the texts of the entries it read whose
  blobs are stored (at most 10,000), acknowledged or not: an import that runs
  out of its fetch budget or fails stores some blobs of an entry it cannot
  finish, and the worker must not reserve what `other` already includes.
  Quota 0 turns the check off. The worker keeps the budget in its database,
  so a restarted worker keeps it until it expires.
- **No current budget, no edits.** While the worker has no budget or its
  budget expired, it admits no live edit, with or without a quota: a
  person's edit fails as transient (the editor reconnects and resends it, and
  nothing is lost) and `update_document` returns `unavailable`. When the host
  cannot install the budget before an `update_document`, the call returns
  `unavailable` without sending the edit. A document the host could not
  reach on a quota change gets a warn event (kind `quota`); it keeps its
  previous budget until that expires.
- **What counts: persistent usage.** `other`, plus the worker's database as
  the transaction leaves it (SQLite's page count times its page size), plus
  the texts recorded but not imported yet (the host stores each as a blob),
  plus the revision people's unrecorded edits will need when their groups
  close, plus the write-ahead log's bound at rest (below). The revision is bounded per
  edited document, as its own text even when documents share one now
  (later edits can make them differ): its size in the worker with its
  overflow pages rounded up and slack for B-tree splits, plus its host
  blob, and the entry's rows. A document's size is first three bytes per
  character of its visible text, which includes text an update makes
  visible by completing earlier ones; only when those bounds would not fit
  are the sizes made exact (the edited document from its text in memory,
  other documents once from their committed state). The check takes no
  savepoint and loads no other document again during a burst of edits;
  sizing the edited text still makes an update to a large document near the
  quota about twice as slow (measured at about 136 ms instead of 68 ms for a
  900 KB document). Because the bound is conservative, a person's edit needs
  more headroom than the same agent edit (several hundred KB on a small
  document): after the group closes, the flat usually sits that far below
  the quota. An edit
  refused for disk quota rolls back completely; nothing is deleted to make
  room, and while the flat is over its quota every live edit is refused, a
  deletion included, since it still adds a revision.
- **A person's edit** is refused with the WebSocket error `disk_quota`, like
  other deterministic rejections: the editor stops syncing, keeps the text,
  offers it for download and warns before the page is reloaded or closed.
- **`update_document`** is refused with `document_capacity`, naming the disk
  quota, and changes nothing, including people's unrecorded edits it would
  otherwise have recorded first.
- **Not checked:** a rollback (`restore` or a rollback intent) and a new
  version's activation, which a save already checked.

**Write-ahead log.** The log is transient and not predicted. After every
commit the worker reads how many frames the log holds (`PRAGMA
wal_checkpoint(NOOP)`, which copies nothing) and truncates it (`PRAGMA
wal_checkpoint(TRUNCATE)`, which first copies the frames into the
database) when there are more than 64. Small commits therefore collect in
the log and are copied and synced together, not one by one. So at rest the log holds at most 64 frames: 32 + 64 × (page size + 24)
bytes, 263,712 bytes with 4 KiB pages, which the check reserves; the host
leaves the actual log out of `other`. A single transaction exceeds that
bound only until its own commit returns. A truncation that a reader keeps
from finishing (busy) or that fails is recorded in the worker's database
(`meta.wal_truncate`, holding the generation of a counter every failure
raises and nothing resets) and retried after
every later commit, by any VM, until one succeeds that saw the latest
failure; the frame count alone would miss a log SQLite restarted
for a small transaction inside a larger file. Until then the log stays
larger; the host's next measurement also truncates a log above that
bound with 4 KiB pages, 263,712 bytes (`checkpoint` host operation). An idle document writes nothing to its log: an unchanged
budget is rewritten only when it is half expired, and a sync with nothing
to do changes no page. Large payloads sit in rows nothing rewrites often:
text reference counts are kept apart from the texts, and each document's
merge base apart from the row whose sequence number every update advances,
so recording a revision or an update rewrites no large text.

The host's metadata in `flats.db` is outside the flat directory and not
counted, as for every other disk quota check.

## Boards

A board's current state, its sessions, undo stacks and edit groups live in
`flats/<slug>/board/board.db`, owned by one `board.Instance` in the host
process ([board technical design](spec/board-technical-design.md)). The host
never writes that database: it reaches it through the instance's apply loop.

**Creating a board** (`CreateBoard`, under the flat lock):

1. Write `content_state` (type `board`, phase `init`). A failure removes a
   new flat row.
2. Save a Draft holding only `flats.json` `{"type":"board","name":...}` and
   make it live as the internal shell version. Building the live shell opens
   `board.db`, which a new board initializes with a forced `created` outbox
   entry. Health checks and trial runs of the shell never open `board.db`.
3. Import the outbox (revision 1, `created`) and set phase `ready`.

At startup every board row still in `init` finishes steps 2 and 3.

`update_board` and `import_board` on a missing slug or an untyped flat first
run the call on a `board.db` opened in place, before step 1. A refused call
removes that database, the blobs it stored and a flat row the call created,
so the slug stays free or the flat stays untyped (rule 33); an applied call
then continues with step 1, and the board's first revisions are `created`
and the call's own.

**Opening.** The host passes the cursor to `board.Open`, which refuses a
`board.db` with the cursor's store id whose outbox never reached `import_seq`.
`sqlite_sequence` keeps the highest sequence number the store assigned after
its entries are acknowledged. A store behind the cursor is older than
`flats.db`, for example after restoring one file from a backup. Without the
refusal its next entries would reuse numbers the cursor already passed, and
step 1 below would acknowledge them unimported. `board.db` commits with
`synchronous=FULL`, so a power loss cannot put it behind the cursor. The check
runs before the instance can record an entry, so the refusal holds across
restarts and ends only when a matching store is back. The flat does not start,
and its log names both numbers. A store that recorded past the cursor before
this check existed passes it: a release without the check already acknowledged
those entries.

`board.Open` also refuses to create a store for a flat that has a cursor.
`flats.db` then imported from a store that is gone: `board.db` does not exist,
or it exists and was never initialized (an empty file, or a schema with no
store id). A store created in its place would start empty under a new store
id. The check above would not apply to it, and its `created` entry would
become a revision that removes every element. The check for a missing file
runs before SQLite opens anything, so the refusal creates no file and leaves a
`-wal` beside the missing file as it is. The flat does not start, and its log
names the file. The refusal ends when the matching store is back. The `-wal`
that was left belongs to the file that is gone. When that same file comes
back, it goes beside the `-wal` that was left. A `board.db` from a backup goes
in with the `-wal` and `-shm` of that backup, or with none, and never beside
the files that were left. A flat with no cursor is not checked, which is how a
board is created.

**Importing** (`importBoardLocked`, under the flat lock). The cursor is
`content_state.import_store` (the board.db outbox id) and `import_seq`:

1. When the board's oldest outbox entry is at or before the cursor, a stop
   came between the `flats.db` commit and the acknowledgement: acknowledge
   through the cursor again.
2. Read entries after the cursor, 100 at a time. Store the bucket snapshots
   each entry added as blobs, checking each against its hash; image assets
   are already blobs, stored by the upload. A file without a blob stops the
   import.
3. One transaction inserts each entry as the next revision (kind, authors,
   message, `rollback_of`, time and file list), its element counts in
   `board_rev_stats` (computed by comparing the changed buckets with the
   previous revision), its `board_imports` row, deletes the hold named by a
   `rollback` entry's operation id, sets `content_head` to the last entry's
   file list, advances the cursor and runs retention. Entries the cursor
   already passed are skipped.
4. Acknowledge: the instance deletes the entries and lowers the snapshot
   reference counts in one apply-loop item.
5. Settle holds (below).

The host imports when an agent write, import or rollback returns
(synchronously, so the result holds its revision), before history reads, pins
and quota changes, before retention and the sweep, and every 5 seconds for a
board whose outbox reported new entries. `content_head` can lag `board.db`,
which stays the source of truth; only revision reads and the sweep use it.
A board's `revisions.changes` hold bucket paths like any revision, but
`list_revisions` and the History panel report the `board_rev_stats` element
counts instead (`elements`), computing a missing row on read.

**Rollback to R** (`RollbackRevision`), under the flat lock:

1. Import, then insert a hold `(op, R)` in `content_holds`.
2. Read R's content from its blobs and set the board to it in one apply-loop
   transaction, which records a forced `rollback` entry and the operation id
   in `board.db` `ops`. It adds no blob and is never refused for disk quota.
3. Import; the rollback revision's import deletes the hold. The result is
   that revision, or `unavailable` when it is recorded but not imported yet.

**Settling holds.** After every board import each hold is checked against
`board.db` `ops`: an operation that is there committed, and its import
releases the hold; an operation that is not there never committed, and its
hold is deleted. Every rollback holds the flat lock from its hold to its
import, so settlement never meets one in progress.

**Disk quota.** The instance checks people's edits, agent writes and imports
itself, after their writes inside the `board.db` transaction
([board technical design 5.4](spec/board-technical-design.md#54-disk-quota)).
The host supplies `other`, the flat directory without `board.db` and its
`-wal` and `-shm` files: a fresh measurement for agent writes and imports,
which hold the flat lock, and a cached one, measured again after a sweep, a
quota change or a retention pass, for people's edits. A refusal is
`board_capacity` for agents and `disk_quota` on the canvas.

## Notebooks

A notebook's current state, its receipts, undo stacks, edit groups and outbox
live in `flats/<slug>/notebook/notebook.db`, owned by one `notebook.Instance`
in the host process ([notebook technical design](spec/notebook-technical-design.md)). The
host never writes that database: it reaches it through the instance's writer.

**Creating a notebook** (`CreateNotebook`, under the flat lock) follows the
board's steps: write `content_state` (type `notebook`, phase `init`), save and
make live a Draft holding only `flats.json` `{"type":"notebook","name":...}`,
whose instance creates one empty top-level page and the `created` entry,
import it as revision 1 and set phase `ready`. At startup every notebook row
still in `init` finishes these steps. `update_notebook` on a missing slug or
an untyped flat creates the notebook only if the call applies; a refused call
leaves no flat, shell or database behind.

**Revision files.** A notebook revision holds page headers
(`pages/<page>/page.json`), page-local block buckets
(`pages/<page>/blocks/<hh>.json`), each inline database's schema and row
buckets, the live images (`assets/<sha256>.<ext>`) and `notebook.json`. A text
edit changes one block bucket, and unchanged files reuse their hashes. Runtime
data (incarnations, versions, receipts, undo) never enters these files.

**Opening.** `notebook.Open` refuses a `notebook.db` behind the cursor, and
refuses to create a store for a flat that has a cursor, as
[for boards](#boards). A `notebook.db` that it would create is a missing file,
a file with no tables, or a store whose first page was never committed.

**Importing** (`importNotebookLocked`, under the flat lock). The cursor is
`content_state.import_store` (the notebook.db store id) and `import_seq`:

1. When the oldest outbox entry is at or before the cursor, a stop came
   between the `flats.db` commit and the acknowledgement: acknowledge through
   the cursor again.
2. Read entries after the cursor, check each file path, the `notebook.json`
   header and every new hash, and store new snapshots as blobs, checking each
   file's size and hash against its blob.
3. One transaction inserts each entry as the next revision, its
   `notebook_imports` row and its page summary in `notebook_rev_pages`
   (added, removed and changed pages, computed from the changed file paths,
   with titles before and after), deletes the hold of a rollback entry, sets
   `content_head`, advances the cursor and runs retention.
4. Acknowledge: only then does the instance release the entries' snapshots
   and update its quota measurement.
5. Settle holds, as for boards.

A crash between any two steps replays without a second revision or missing
content. The host imports when an agent write or rollback returns, before
history reads, pins, quota changes, retention and the sweep, and every 5
seconds for a notebook whose outbox reported new entries. A failed background
import retries with a growing delay, from 5 seconds up to 5 minutes, and a
successful import clears it. `list_revisions` and the History panel report
the changed pages (`pages`) instead of board element counts.

**Rollback to R** imports, holds R in `content_holds`, reads R's files from
their blobs and sets the whole notebook to them in one writer transaction,
which records a forced `rollback` entry. It adds no blob and is never refused
for disk quota or content limits. The result is the new revision, or a
`warning` without a revision when it is recorded but not imported yet.

**Disk quota.** The instance checks every edit, people's and agents', inside
its write transaction against the per-flat disk quota. The usage counts
`notebook.db`, its WAL, the rest of the flat directory (revision blobs
included) and reservations for revision files not imported yet. Agent writes
take a fresh measurement under the flat lock; people's edits use one at most
60 seconds old, and a missing measurement refuses with `unavailable`, never
as zero usage. Retention, the sweep, quota settings and a config reload
measure again. While the notebook is over quota every edit is refused, even
one that shrinks it; a rollback is still applied. A refusal is
`notebook_capacity` with reason `disk_quota`. If not even the refusal of a
person's edit fits, the edit stays pending in the tab, which shows it as not
saved and sends it again. A tab opened while the notebook is over quota gets
no editing session and shows it read-only.

## Sheets

A sheet's current state, its receipts, edit groups and outbox live in
`flats/<slug>/sheet/sheet.db`, owned by one `sheet.Instance` in the host
process ([sheet technical design](spec/sheet-as-built-technical-design.md)). The host
never writes that database: it reaches it through the instance's writer.

**Creating a sheet** (`CreateSheet`, under the flat lock) follows the
notebook's steps: write `content_state` (type `sheet`, phase `init`), save
and make live a Draft holding only `flats.json` `{"type":"sheet","name":...}`,
whose instance creates one empty tab named `Sheet1` and the `created` entry,
import it as revision 1 and set phase `ready`. At startup every sheet row
still in `init` finishes these steps. `update_sheet` on a missing slug or an
untyped flat creates the sheet only if the call applies; a refused call
leaves no flat, shell or database behind.

**Revision files.** A sheet revision holds the manifest `sheet.json` (the
tabs in order with their names and frozen rows and columns), the axes of each
tab (`tabs/<tab>/axes.json`: row and column identities in order, and column
widths) and row files (`tabs/<tab>/rows/<first>-<part>.json`: the cells of
up to 256 filled rows with their formats, formulas in a stored form that is
relative to the cell). An edit of one cell changes one row file, a sort
changes only the axes, and unchanged files reuse their hashes. Calculated
values, the calculation date, receipts and undo never enter these files.

**Loading.** Core holds each running sheet through a handle that opens the
instance on demand. `sheet.Open` refuses a `sheet.db` behind the cursor, as
[for boards](#boards). Core stops a sheet with no connection, no request in
flight, no open edit group, an empty outbox and no live read for 10 minutes
under the flat lock, and its workbook leaves memory. The next request opens
it again. The instance checks and stops in one step (`StopIfIdle`), and core
asks it only while no request holds the instance, so a read that just
returned a cursor keeps the sheet loaded and no request meets a stopped
instance. An unloaded sheet still counts as running.

**Importing** (`importSheetLocked`, under the flat lock). The cursor is
`content_state.import_store` (the sheet.db store id) and `import_seq`:

1. When the oldest outbox entry is at or before the cursor, a stop came
   between the `flats.db` commit and the acknowledgement: acknowledge through
   the cursor again.
2. Read entries after the cursor. Check that each file path has one of the
   three shapes above, that the manifest is present, that the entry carries a
   calculation date and that every new hash is named by a file. Store new
   snapshots as blobs, whose hash is checked as they are stored, and check
   that the blob of every file exists with its size.
3. One transaction inserts each entry as the next revision, its
   `sheet_imports` row with the calculation date, and its tab summary in
   `sheet_rev_tabs` (tabs that only one of the two revisions has, and tabs
   whose manifest entry, files or place in the tab order differ, with names
   before and after), deletes the hold of a rollback entry, sets
   `content_head`, advances the cursor and runs retention.
4. Acknowledge: only then does the instance release the entries' snapshots
   and update its quota measurement. When step 2 stored blobs and a later
   step failed, the instance measures the directory again at once: the
   retry finds those blobs in the store and reports no new bytes.
5. Settle holds: drop the hold of a rollback that left no outbox entry and
   no longer calculates.

A crash between any two steps replays without a second revision or missing
content. The host imports when an agent write or rollback returns, before
history reads, pins, quota changes, retention and the sweep, and every 5
seconds for a sheet whose outbox reported new entries. A failed background
import retries with a growing delay, from 5 seconds up to 5 minutes, and a
successful import clears it. `list_revisions` and the History panel report
the changed tabs (`tabs`).

**Reading a revision** leases its files and passes them to the instance with
the calculation date of its `sheet_imports` row. The instance calculates the
revision with that date, so a retained revision always shows the same
values, also after a restart.

**Rollback to R** imports, holds R in `content_holds` under an operation id
that names R, reads R's files from their blobs and sets the whole sheet to
them in one writer transaction, which records a forced `rollback` entry with
that operation id. The import reads the target revision from the id. The
rollback adds no blob and is never refused for disk quota or sheet limits.
It holds the flat lock for the import and the hold, then lets it go while
the sheet calculates the target, and takes it again for the import after
it. Settlement leaves the hold of a rollback in that state alone. The result
is the new revision, also when another import recorded it meanwhile (it is
found by its operation id in `sheet_imports`), or a `warning` without a
revision when it is recorded but not imported yet.

**Disk quota.** The instance checks every edit, people's and agents', inside
its write transaction against the per-flat disk quota. The usage counts
`sheet.db`, its WAL, the rest of the flat directory (revision blobs included)
and reservations for revision files not imported yet. Agent writes take a
fresh measurement under the flat lock; people's edits use one at most 60
seconds old, and a missing measurement refuses with `unavailable`, never as
zero usage. Retention, the sweep, quota settings and a config reload measure
loaded sheets again. While the sheet is over quota every edit is refused,
even one that shrinks it; a rollback is still applied. A refusal is
`sheet_capacity` with reason `disk_quota`. The scratch files of large undo
payloads live under `cache/sheet-undo/` in the data directory, outside the
flat's directory, and count toward no quota.
