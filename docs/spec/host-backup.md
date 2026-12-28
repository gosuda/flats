# Host backup

Status: implemented.

## Summary

Flats has no command that copies a whole host. An operator must stop the host
and copy the data directory, or write a script that knows every live database.
This spec adds `flats backup`, which copies a host into a new directory while
the host serves, and `flats backup --verify`, which checks such a copy without a
host.

- `flats backup --out PATH` writes the copy and a manifest with the Flats
  version, and the size and SHA-256 of every file. `--exclude-secret-key` leaves
  `secret.key` out, so an operator can keep the key apart from the data.
- `flats backup --verify PATH` opens each database of a copy, compares the
  files with the manifest, and checks that the parts of the copy fit together.

The request is issue #223. The requester chose on 2026-11-14 that a running
host is never paused. The copy checks itself, and it fails, to be run again,
when a change during the copy could make it inconsistent.

On 2026-12-12 the operator allowed a short hold on each attempt. The outbox
databases and `flats.db` used to start their snapshots together without a lock,
and the check caught a change between two of them. A host under constant writes
could fail that check on every attempt, and a CI run of the backup of a running
host failed this way. Now the command holds the write lock of `flats.db` while
the snapshots of these databases start, so that no import happens between them
(rule 15). It waits for nothing while it holds the lock, and it ends a try that
has held the lock for one second. The host's transactions of `flats.db` that
can write wait for the hold. The command now needs write permission on
`flats.db`.

## Before this change

- [Configuration](../configuration.md#what-to-back-up) says to stop the host and
  copy the whole data directory, and that Flats has no supported way to take a
  backup from a running host.
- A plain copy of a live SQLite database can lose recent commits. SQLite's
  backup API copies one database, not the host.
- A document, a board, a notebook and a sheet each keep an outbox in a database
  of their own, and `flats.db` keeps a cursor into it
  (`content_state.import_store` and `import_seq`). The outbox databases and
  `flats.db` must come from one moment, or a flat does not start, loses its
  newest revisions, or stops importing
  ([configuration](../configuration.md#what-to-back-up),
  [boards](../revision-store.md#boards)).
- Revision blobs are written once. The sweep deletes a blob that nothing
  references and that is older than 10 minutes
  ([blob sweep](../revision-store.md#blob-sweep)).
- `snapshotAs` and `vacuumInto` in `internal/core/data.go` copy one flat's data
  database through a read-only connection with `VACUUM INTO`. Nothing copies the
  other stores or the host.
- Nothing pauses the whole host. Each flat has a storage lock that rename,
  delete, rollback, publish and the sweep take, and a separate process cannot
  take it.

## Scope

In scope: the two modes of the command, the layout and manifest of a copy, the
order in which the command copies and checks, the failures and their exit
codes, and the docs.

Out of scope:

- A restore command. A restore is the documented manual step, with a
  `--verify` before it. A command that restores is a later change.
- Scheduling, upload to a remote store, compression, encryption of the copy and
  incremental copies.
- A pause of the running host beyond the hold of rule 15. The requester chose
  a copy that checks itself.
- Key rotation (#224 item 2). [Secret key rotation](secret-key-rotation.md)
  adds it, and its rule 26 says what this command does around a rotation. The
  command never copies a pending key (rule 3). It refuses in its preflight while
  a rotation waits for its finish, and while the key at the key path sealed none
  of the values (rule 12). A write of the key file during a copy fails the copy
  (rule 22). The key path setting (#224 item 1) is implemented, and the command
  reads the key through the location that it adds.
  [Secret key path](secret-key-path.md) says how rules 12, 22, 24, 28, 30, 31
  and 35 apply to it.

## The copy

1. The copy is a new directory `PATH` that holds `manifest.json`, `data/` and,
   only when the configuration file lies outside the data directory,
   `config.json` and the `config-history/` folder that the host keeps beside it.
   `data/` mirrors the data directory. A configuration file inside the data
   directory is copied once, as `data/config.json`, and so is its
   `config-history/`.
2. The copy holds everything that
   [What to back up](../configuration.md#what-to-back-up) names, including the
   optional `cloudflare-quick/`, and `config-history/`. Each path belongs to one
   class, and the class decides the step and the way of copying:

   | Class | Paths below the data directory | Steps | Copy |
   | --- | --- | --- | --- |
   | Write-once files | `flats/<slug>/revisions/blobs/`, `flats/<slug>/design/blobs/`, `versions/`, `draft-revs/`, and `snapshots/` | 14 and 17 | rule 6 |
   | Databases | `flats.db`, and for each flat `data/db.sqlite`, `previews/<host>/db.sqlite`, `board/board.db`, `notebook/notebook.db` and `sheet/sheet.db` | 15 and 16 | rule 4 |
   | Guest files | `flats/<slug>/data/files/`, and `previews/<host>/` apart from its database | 18 | rule 7 |
   | Host files | everything else that rule 3 does not leave out: `config.json`, `config-history/`, `secret.key`, `secret.key.recovery` and its `.id`, `tsnet/`, `portal/`, `netbird/`, `zrok/`, `zrok-environment/`, `cloudflare-quick/`, `network-retirements/`, `flats/.lifecycle/` and each `restore-journal.json` | 18 | rule 6 |

3. The command leaves out, and the manifest lists in `excluded`:
   - `logs/`, `cache/`, `run/`, `runtime/`, `backups/` and `flats.lock`. `cache/`
     holds the scratch files of running notebooks and sheets
     (`cache/notebook-spills/`, `cache/sheet-undo/`), which are never in a copy;
   - `cli.credential`, the local credential that the host writes again at each start, and its temporary file
     `.cli.credential-*` ([built-in authentication](built-in-auth.md), rule 53);
   - the `-wal`, `-shm` and `-journal` file of each SQLite database, because the
     snapshot of rule 4 holds its commits;
   - below a flat's directory: `health-check/`, `restore-trial/` and the
     temporary directories of a restore (`data.restore`, `data.restore-old`);
   - below `revisions/` and `design/`: `tmp/`;
   - a snapshot that is being written (rule 14);
   - `secret.key.next`, the pending key of a rotation, and a temporary key file
     `.secret-key-*`, which the creation of a key at the first start and
     `flats secret restore-key` can leave after a crash. The command leaves them
     out with and without `--exclude-secret-key`
     ([secret key rotation](secret-key-rotation.md), rule 26).
4. Each SQLite database is copied as a snapshot made with `VACUUM INTO` from a
   read-only connection with a busy timeout of 5 s. `VACUUM INTO` cannot run
   inside a transaction, so for the group of rule 15 the command first copies
   each database with SQLite's backup API, from a read transaction that started
   with the others of the group, into a temporary file of mode 0600 in the
   partial directory. It makes the snapshot from that file and removes it. The
   temporary file holds the pages of its database as they are, free pages
   included, and the command writes it without a sync. The temporary files of
   the group exist at the same time, so the folder of `PATH` needs room for them
   besides the copy. A crash can leave them in the partial directory (rule 23).
   The snapshot holds every commit up to its moment, has no `-wal` or `-shm`,
   and is consistent by itself. The command snapshots one database at a time, so
   that the host's own checkpoints resume between two snapshots, with one
   exception: the read transactions of the group of rule 15 start together, and
   each one ends when its database is in its temporary file. A snapshot that
   cannot start within the busy timeout is tried again, up to 3 times. After the
   third the backup fails with "run the backup again" (rule 30). The command
   syncs each snapshot file and computes its SHA-256 after the last snapshot, so
   that this work does not lengthen the time between two snapshots. The manifest
   lists each database in `databases`, with its path and kind (`flats`, `data`,
   `preview`, `board`, `notebook` or `sheet`).

   The snapshot of a `sheet.db` then gets the check that a host runs before it
   opens a sheet: the schema of this release, the size of each row and the
   class of each number. `VACUUM INTO` moves the cells of each row as they are
   and reads no value whole, so the snapshot of a damaged `sheet.db` costs no
   more memory than another. A snapshot that the check refuses stays in the
   copy as it is, and the backup goes on. A host keeps such a sheet closed;
   keeping its rows lets the operator repair it or take its data out later,
   and the rest of the host is still backed up. Failing the whole backup
   would leave every other flat without a copy until the sheet is repaired.
   The manifest lists the refused file in `refused`, with the reason, and the
   output names it. No later step reads its rows: neither the coherence test
   of rule 16 nor any check of rule 27.
5. A flat's `data/db.sqlite` is the database of a server flat, of a document
   (the docs worker's) or of a flat with no database yet. It is an outbox
   database when its flat is a document. A `board.db`, a `notebook.db` and a
   `sheet.db` are outbox databases. Rule 16 treats the four the same way.
6. A file of the classes write-once and host is copied as it is, with its content
   read while the host may write it. It is stable when its size and modification
   time are the same before and after the copy. An unstable file is copied again,
   up to 3 times. A host file that is still unstable fails the backup. A
   write-once file that is still unstable is skipped and listed in `skipped`,
   because the host writes such a file once and a partial copy of one that is
   being written is not part of a finished state. On Windows the command opens a
   file with sharing for reading, writing and deleting, as `durable.ReadFile`
   does. The copy computes the SHA-256 of each file from the bytes it reads. A
   write-once file that the first pass skipped and the second pass copies is
   listed in `files` and not in `skipped`.
7. A guest file is copied once with the same read. When it changes during the
   copy, the command reads it again up to 3 times and keeps the last read. It
   then lists the path in `unstable`, and the backup does not fail. A flat may
   write its files all the time, and rule 33 says what that means.
8. A file or directory that is gone when the command opens it is skipped and
   listed in `skipped` when the host removes it on purpose while it runs: a
   write-once or guest file (pruning, the sweep, the flat itself), a flat's
   `previews/` directory and anything below it (a preview expires, directory and
   database with it), a file of
   `config-history/` (the host keeps the newest 10), and an entry of
   `network-retirements/` (a finished retirement). For `flats.db`, the
   `data/db.sqlite`, `board.db`, `notebook.db` and `sheet.db` of a flat, and every
   other host file, the command waits 100 ms and tries again, up to 3 times,
   because a restore of a legacy snapshot replaces `db.sqlite` by a rename. It
   fails the backup when the path is still gone.
9. The command copies regular files and directories. It does not follow a
   symbolic link or a Windows junction, and it does not open a FIFO, a socket or
   a device file. It lists each such entry in `skipped` with its path and kind.
   The two exceptions are `secret.key` and `secret.key.recovery`, which the host
   follows when they are links (rule 13 of the
   [secret key recovery](secret-key-recovery.md) spec). The command copies the
   bytes of their targets. This rule applies to entries below the data directory.
   The data directory itself may be a link, and the command follows it. An
   entry whose name the manifest cannot list exactly (rule 26), such as one
   with a backslash, is skipped the same way, with a folder's contents, and
   so is such a file of `config-history/` beside a configuration outside the
   data directory.
10. On Unix the command creates files with mode 0600 and directories with mode
    0700. On Windows a new file takes the access list of its folder, and the
    command sets none. A copy holds every secret that the host holds, apart from
    `secret.key` when it is excluded: the sealed values and operator tokens in
    `flats.db`, and the identities in `tsnet/`, `portal/`, `netbird/`,
    `zrok-environment/` and `cloudflare-quick/`. The docs say to keep a copy as
    protected as the data directory and to use a folder that only the operator
    can write. The command does not check who can write the folder.
11. The command changes no content of a flat. It opens files for reading and
    databases read-only, with one exception: `flats.db`. It opens `flats.db`
    for writing to check that it may (rule 12 and step 1 of rule 15), and it
    takes the write lock of `flats.db` through a read-write connection to start
    the group of rule 15 and releases it without a write. On Unix, closing a
    file drops every lock that the process holds on it. So the command opens
    and closes no database file itself, outside SQLite, while it has a
    connection to that database open. The command takes no host lock
    (`flats.lock`). SQLite's read lock does not block the host's writes in WAL
    mode. The command closes the read-write connection while its read-only
    connection to `flats.db` is open, so the close does not checkpoint
    `flats.db`, and the data directory keeps the files that a read-only
    connection leaves. Opening a database of a stopped host creates its `-shm`
    file, and an empty `-wal` file when it has none. That needs a writable
    folder, and the command stops with that error when it has none. A copy of a
    stopped host is exact, because nothing changes during the copy.

## Order and checks

The order matters, because the parts depend on each other. The command runs
these steps and no other:

12. **Preflight.** It selects the configuration and the data directory with
    `--config PATH` or `--data DIR`, as `flats secret backup-key` does. It does
    not call the host, so `--url` does not apply. It refuses before writing
    anything when `--out` names something that exists, even a link; when its
    folder does not exist or is not a folder; when it is inside the data
    directory; when the data directory is inside it; or when `flats.db` is not the
    database of a host of this release, which means a file that is no Flats
    database or a `user_version` other than the one this binary expects (rule 25).
    A host of an older release migrates its `flats.db` when it starts, and the
    refusal says so and names the copy by hand. With `host.secret_key_path`, it
    also refuses, before it opens any database, when the checks of rule 3 of
    [secret key path](secret-key-path.md) fail or the key cannot be read. Only the
    refusal for a key that cannot be read names `--exclude-secret-key`, which skips
    the read and not the checks. The database
    check comes after the refusals above, because
    it opens a database, and opening `flats.db` of a stopped host creates its
    `-shm` file, and an empty `-wal` file when it has none (rule 11). After the
    database check the command refuses when it cannot open `flats.db` for
    writing. The refusal names the file and says that the backup needs write
    permission on it for the write lock of rule 15. A user who can only read
    the data directory cannot back it up. The command also refuses in the two
    states of rule 22 of
    [secret key rotation](secret-key-rotation.md), with the message of that
    rule and before it writes anything: a pending key of a rotation waits, or
    the key path holds a valid key and every sealed value carries the key ID of
    another key. This covers a rotation that stopped before it wrote the key
    file, and a rotation with `--out` whose new key is not at the key path yet.
    The command reads the key IDs for this refusal from `flats.db` without the
    host lock and without a migration, so the refusal comes after the database
    check, and after the refusal for a configured key that cannot be read, also
    while a pending key waits. That earlier refusal names the pending key file
    and `flats secret rotate-key` when a file is at the pending name. With
    `--exclude-secret-key` the command reads no key for the second
    state and makes the copy there. For the first state it still reads the
    pending key file when one exists. When a sealed value carries the ID of
    that key, it reads the key file too, only to compare the two, and a key
    file that is missing or cannot be read counts as different (rule 26 there).
    It creates a new
    directory `PATH.partial-<random>` in the same folder, with mode 0700. All
    writes go there.
13. **Survey.** For each flat directory below `flats/` it lists the directory and
    those of its subdirectories `data/`, `board/`, `notebook/` and `sheet/` that
    exist.
    Each has the file identity that the system gives (the inode on Unix, the file
    index on Windows) and its creation time where the system has one. It lists
    the entry names of `flats/.lifecycle/` and each `restore-journal.json` with
    its size and modification time. It reads `secret.key`, or the key at the
    configured path. A journal that exists
    now is data and is copied. It is not a failure.
14. **Write-once files, first pass.** It copies the write-once class. A snapshot
    is the file `<kind>-<ms>.sqlite` and, in the current format, the directory
    `<kind>-<ms>.sqlite.data/`, which is complete when it holds
    `.flats-snapshot-complete`. The host restores the directory of a complete
    snapshot and otherwise the file alone (`installSnapshot`). The command copies
    the file of every snapshot, and the directory of every complete one. A
    snapshot with a directory and no marker is being written or was abandoned by
    a crash. The command leaves it out whole and lists it in `excluded`. A
    snapshot with no directory is a legacy snapshot, and the command copies its
    file.
15. **Databases.** It snapshots, one at a time, every database of the flats that
    is not in the group below: `data/db.sqlite`, each preview database,
    `board.db`, `notebook.db` and `sheet.db`. It then snapshots `flats.db` and
    the outbox databases (rule 5) of the flats that have a cursor in the live
    `flats.db` (`content_state.import_store` is not empty) so that no import
    happens between their snapshots, in these steps:

    1. It opens `flats.db` for writing and closes it, as rule 12 does, and
       fails the backup when it cannot. SQLite opens a file that the process
       cannot write read-only, and step 2 would then hold no lock. The command
       makes this check once in each attempt of rule 16, while it has no
       connection to `flats.db` open (rule 11). It then opens a read-only
       connection to each database of the group and reads its schema, with the
       busy timeout and the tries of rule 4. A database that is gone, `flats.db`
       at this check included, is handled by rule 8. One that cannot be opened
       or read fails the backup, and the command takes no lock.
    2. It opens a read-write connection to `flats.db` and takes its write lock
       (`BEGIN IMMEDIATE`) with the busy timeout of rule 4.
    3. It starts a read transaction on each connection of step 1, `flats.db`
       first, without a busy timeout. A read transaction that cannot start at
       once ends the try. In WAL mode it does not wait for a writer, and every
       database of the group that the host has opened since its start is in WAL
       mode.
    4. It releases the lock without a write and closes the connection of step 2
       (rule 11).
    5. It copies all databases of the group at once, each from its read
       transaction into its temporary file, and ends each read transaction when
       its copy is done. Then it makes each snapshot from its temporary file
       (rule 4).

    The command waits for nothing while it holds the lock. Before each read
    transaction of step 3 it checks the time, and it ends the try when one
    second has passed since step 2 took the lock. So it holds the lock for at
    most one second and the start of one read transaction. A try also ends
    when a read transaction of step 3 cannot start at once, and, without the
    lock, when step 2 cannot take the lock within the busy timeout.

    When a try ends, the command releases the lock, ends the read transactions
    that it started, and tries again, up to 3 tries in all. When a read
    transaction could not start, the command reads that database before the next
    try, outside the lock and with the busy timeout. When that read cannot start
    either, the next try ends there, without the lock. After the third try the
    backup fails with an error that names the cause of the third try and ends
    with "run the backup again" (rule 30): the database that was busy, the write
    lock of `flats.db`, or the bound of one second. An interrupt ends the try
    and the backup (rule 23), with the lock released and every read transaction
    ended, and the command does not try again. When the group holds no outbox
    database, the command takes no lock and snapshots `flats.db` as any other
    database.

    The host starts each transaction of `flats.db` that can write with `BEGIN
    IMMEDIATE` (`store.Open`). Such a transaction waits for the write lock under
    the busy timeout of 5 s, and so does a read that the host runs in one. One
    that started with a plain `BEGIN`, read and then wrote would fail at once
    while another connection holds the lock. Three tries of one second each
    stay at least one second below that busy timeout, so a transaction of the
    host that waits through all three holds does not fail because of them.

    The group holds at most 64 outbox databases, in the order of the flat names,
    so that the command holds a bounded number of files open on a host with many
    flats. The other outbox databases are snapshotted one at a time before the
    group. A flat that gets its cursor after the command read the live
    `flats.db` is found by rule 16.
16. **Coherence.** An outbox database (rule 5) fits the cursor of its flat in the
    copy of `flats.db` when the cursor lies between what the outbox has
    acknowledged and what it has created: `acked <= import_seq <= last`. `last` is
    the highest outbox sequence (`sqlite_sequence` of the table `outbox`, or
    `flats_docs_outbox`). `acked` is the lowest sequence that is still in that
    table, minus one, or `last` when the table is empty. A running host keeps this
    true at every moment: it creates an entry, `flats.db` imports it and moves the
    cursor, and then the host acknowledges the entry by deleting it
    ([boards](../revision-store.md#boards),
    [notebooks](../revision-store.md#notebooks) and
    [sheets](../revision-store.md#sheets), importing, step 1; for a document,
    [Importing](../revision-store.md#importing), step 1). When the store id of the
    database (the `store` row of its `meta` table, or `flats_docs_meta` for a
    document) differs from `import_store`, there is nothing to compare. A flat with
    no cursor, and a flat whose outbox database does not exist, have nothing to
    compare. The host runs the upper half of this test when it opens a board, a
    notebook or a sheet (`checkImportCursor`) and no test for a document. The
    command applies the whole test to all four, except a refused `sheet.db`
    (rule 4), which a host does not open. The host also refuses a board or a
    notebook that has a cursor and a database that is missing or empty
    ([boards](../revision-store.md#boards), opening). The command does not test
    for that state: such a copy passes this rule, and the restored flat does not
    start.

    The snapshots of the group of rule 15 keep this test true. Their read
    transactions start while no cursor in `flats.db` can move. The host
    acknowledges an entry only after `flats.db` imported it, so such a snapshot
    of an outbox database has acknowledged nothing above the cursor (`acked <=
    import_seq`). It already holds every entry that `flats.db` imported, because
    an entry exists before its import (`import_seq <= last`).

    Two snapshots that do not start at one moment can break the test in two ways:

    - `import_seq > last`: an entry was created and imported after the snapshot of
      the database and before the snapshot of `flats.db`. A restored board,
      notebook or sheet in that state does not start. A restored document starts,
      and its next import acknowledges through `import_seq`, which deletes every
      outbox entry up to that number, so the new entries that reuse those numbers
      are dropped unimported ([docs app](../internal/docs-app.md)).
    - `acked > import_seq`: entries were imported and acknowledged after the
      snapshot of `flats.db` and before the snapshot of the database. Their
      revisions are in no database of the copy, and the restored host does not
      notice that.

    An entry that is only created in the gap, or that the `flats.db` snapshot
    imported and the database snapshot still holds, keeps the test true. The second
    entry is at or before the cursor, and the host acknowledges it again.

    Only an outbox database outside the group can fail it: that of a flat that
    is not in the group because more than 64 flats have a cursor, and that of a
    flat whose cursor appeared after the command read the live `flats.db`. The
    command still checks every outbox database. When the test fails, the command
    snapshots the group again as a whole. A database that the check found and
    that was not in the group joins it. Then it checks every outbox database
    again, up to 3 attempts in all. After the third it fails the backup. Under
    constant writes to more outbox databases than one group holds the attempts
    can fail again and again, and the docs advise a stopped host then.
17. **Write-once files, second pass.** It copies the write-once files that are new
    since the first pass. This pass starts after the last snapshot. A blob that a
    snapshot references is in the copy, unless the host created the blob after the
    first pass, unreferenced it, and the sweep deleted it before this pass. The
    sweep deletes only a blob that is older than 10 minutes, so that needs a copy
    that runs longer than that. Rule 27 finds such a loss.
18. **Guest files and host files.** It copies the guest class and the host class.
19. **Survey again.** It lists what step 13 listed. The backup fails when a flat
    directory appeared or disappeared, when a directory of step 13 that existed
    then has another identity or is gone, when an entry of `flats/.lifecycle/`
    changed, or when a `restore-journal.json` appeared, disappeared or changed. A
    `data/`, `board/`, `notebook/` or `sheet/` directory that did not exist at step
    13 and exists now is not a failure, because a flat creates `data/` at its first
    use of a database. A create, rename, delete or data restore ran during the copy
    otherwise.
20. **Verification.** It runs the checks of rules 25 to 28 on the copy in
    `PATH.partial-<random>`, with the manifest that it holds in memory. Its first
    check reads every written file again from the destination and compares it with
    the hash that rule 4, 6 or 7 computed, so a failed write to the destination is
    found.
21. **Publish.** It writes `manifest.json` into the partial directory, syncs the
    files and the directory, and moves the partial directory to `PATH` in a way
    that fails when anything exists there, an empty directory included. When
    something exists by then, the command refuses and removes the partial
    directory.
22. `secret.key` is read at step 13 and again at step 18. When the two reads
    differ, the command fails the backup, so a key change during the copy, such as
    a rotation, never pairs one key with the other key's `flats.db`. With
    `host.secret_key_path`, both reads use the configured file, the second one
    without the refusal of a file at `<data>/secret.key`, and a file that is
    gone at the second read fails the backup the same way. The rule holds for
    the key file: `flats secret rotate-key` writes it during a rotation, and
    that write during a copy fails the copy. The rule does not hold for the
    recovery copy. While the recovery copy holds the old key, between the write
    of the key file and the write of the recovery copy or after that write
    failed, a copy holds a recovery copy that does not open its `flats.db`. A
    copy with its `secret.key` is still complete, and a copy with
    `--exclude-secret-key` cannot be restored with the password. The start
    reports a recovery copy that is out of date, and this command does not
    ([secret key rotation](secret-key-rotation.md), rule 26).
23. On any failure, and on an interrupt (Ctrl-C or SIGTERM) before step 21, the
    command removes the partial directory and exits with a failure. `PATH` never
    holds an incomplete copy. After a crash a `PATH.partial-<random>` can stay. It
    has no claim to be a copy, and it can be removed.

## `flats backup --out`

```text
flats backup --out PATH [--exclude-secret-key] [--config PATH | --data DIR] [--json]
```

24. The command works with the host running and with the host stopped. It runs
    on the machine of the data directory and does not use the management API.
    With `--exclude-secret-key`, `data/secret.key` is not copied and the manifest
    records `secret_key: "excluded"`. The recovery copy `secret.key.recovery` and
    its `.id` file stay, so a copy without the key can still be restored with
    `flats secret restore-key`. With `host.secret_key_path`, the walk leaves out
    `<data>/secret.key` as well and lists it in `excluded`, the manifest records
    `secret_key: "external"`, and the flag means that the command does not read
    the key ([secret key path](secret-key-path.md), rules 16 to 18). A holder of the copy can guess the recovery
    password offline, as
    [secret key recovery](secret-key-recovery.md#the-recovery-copy) says. The
    output names the folder, the number of files and bytes, whether a secret key
    is in the copy, the number of retries that it needed, the skipped and unstable
    paths, each refused `sheet.db` with its reason (rule 4), and the text that the copy holds secrets and must be protected. It
    prints text. With `--json`, a failure prints as JSON, as for every command.

## `flats backup --verify`

```text
flats backup --verify PATH [--json]
```

25. The command needs no host, no configuration and no data directory. It reads
    `PATH` and writes nothing. It opens every database with `mode=ro` and
    `immutable=1`, which creates no file and changes no byte, and it does not use
    `store.Open`, which migrates an older database. A `flats.db` whose
    `user_version` is not the one that this binary expects stops the command with
    a refusal that names the Flats version in the manifest and says to run
    `--verify` with that version. A `-wal`, `-shm` or `-journal` file beside
    `flats.db` fails the check, and the command then does not open `flats.db` in
    a way that could create a `-shm`. A copy made by this command holds none of
    them. This failure exits with status 1, not with the refusal of status 78,
    because the command does not read the schema version of such a database.
26. **Manifest.** `manifest.json` must exist, name a format that this version
    knows (`format` is `1`), and list every file below `PATH` with its size and
    SHA-256. A listed file that is missing, a file below `PATH` that is not listed
    apart from `manifest.json`, and a size or hash that differs fail the check.
    Every path by which the manifest names a copied file or database (the
    entries of `files`, `databases` and `refused`) is relative, clean,
    slash-separated and valid UTF-8, with no backslash, no volume, no leading slash and no `.` or `..`
    element, and lies below `data/` or is `config.json` or a file of
    `config-history/`. The check is the same on every system. A path of
    another spelling fails before any file is looked up or opened by it. The
    command looks a listed path up among the names that the folders of the
    copy give their entries, so a spelling that a system resolves to another
    entry, by case, by a short name or by a trailing dot, is a missing file.
    The entries of `skipped` are different: they describe names of the source
    that the copy left out (rule 9), as the source spells them, so one may
    hold a backslash or other spelling that a path of a copied file may not.
    No file is looked up by them.
    The manifest also records the number of attempts that rule 16 needed
    (`attempts`).
27. **Databases and parts.**
    - Each database that the manifest lists in `databases` has a path of rule
      26 that the layout of rule 2 makes a database of the listed kind, exactly
      as written, and is a listed file of the copy; otherwise it fails before
      anything opens it. It passes `PRAGMA quick_check` with the result `ok`.
      A `sheet.db` first passes the sheet check of rule 4, because
      `quick_check` reads a value of another class in a column of numbers
      whole. A database that fails either fails the check of the copy, and so
      does the outbox database of a flat that `flats.db` names when the
      manifest does not list it as a database. A rejected or unchecked
      database reaches no other reader: neither the coherence test nor the
      blob check below reads it.
    - The checks build paths from the flat names in `flats.db` and the blob
      hashes in the databases. A flat name that is no single folder name of
      rule 26, and a hash that is no lowercase SHA-256, fails the check of
      the copy and is not looked up.
    - A `sheet.db` that the manifest lists in `refused` must still fail the
      sheet check; it gets no `quick_check` and no other reader, and the check
      notes it. One that passes the sheet check fails the check of the copy.
    - Every outbox database is coherent with `flats.db` (rule 16).
    - Every blob that the flat needs exists in the copy, under that flat's
      `revisions/blobs/` or `design/blobs/`. A flat needs the hashes in
      `content_head`, `revision_files` and `content_sources` of `flats.db`, and
      the `hash` of every row of the table `assets` of its `board.db` and its
      `notebook.db`. A sheet also needs the hashes that its `sheet.db` names: the
      files of its newest revision (`files` of the table `meta`) and of every
      pending entry (`files` of the table `outbox`), which are the hashes that the
      [blob sweep](../revision-store.md#blob-sweep) keeps for a sheet. A file whose
      bytes `sheet.db` still holds in its table `snapshots` waits for its import
      and has no blob yet, so the check does not ask for one. The blob sweep keeps
      more than this, such as the blobs that live undo state names, and the check
      does not read them.

    The check is for what a copy, a crash or a failed disk can leave. A copy
    edited by another program to hold values Flats never writes is outside
    what the check promises: the path, class and length checks refuse what
    they find, as defence in depth, without a claim that they are complete.
28. **Key.** When the copy holds `secret.key` and `flats.db` holds sealed values,
    every flat secret and every operator key record with a stored value opens with
    that key. The code is the one of `flats secret restore-key` (rule 22 of its
    spec), reading the immutable connection of rule 25. When the copy has no
    `secret.key`, the command says so and skips this check. With
    `secret_key: "external"`, `flats backup --out` checks the copy against the key
    that it read, and the standalone `--verify` has no key and reports a note
    ([secret key path](secret-key-path.md), rules 17 and 19).
29. The output lists each failure with its path and reason, and ends with the
    count. It prints `ok` and the Flats version that made the copy when nothing
    failed.

## Exit codes and failures

30. A usage mistake, such as both `--out` and `--verify`, or neither, exits with
    status 2. A refusal exits with status 78, like `flats key`: an existing
    `PATH`, a missing or unusable folder, a `PATH` inside the data directory, a
    data directory with no `flats.db`, a `flats.db` that is no Flats database, a
    `user_version` that rule 25 refuses, a `flats.db` that the command cannot
    open for writing (rule 12), and, with `host.secret_key_path`, a
    key that the checks of rule 3 of [secret key path](secret-key-path.md) refuse
    or that cannot be read. A state in which the start refuses because of a key
    rotation is a refusal too (rule 12, and rule 26 of
    [secret key rotation](secret-key-rotation.md)).
    Any other failure exits with status 1: an unstable host file after 3 copies, a
    database that stays busy after 3 tries (rules 4 and 15), a group of rule 15
    that cannot start in 3 tries, a `flats.db` that the command can no longer
    open for writing at step 15, a database that stays incoherent after 3
    attempts, a change of the layout during
    the copy (rule 19), a changed key (rule 22), a failed verification, and an
    input or output error such as a full disk, and, with `host.secret_key_path`,
    a key that does not open the sealed values of the copy and a copy that holds
    the bytes of the key. The last two say that a second run does not clear them.
    A failure that a second run can clear says so: "run the backup again".
31. A refusal writes nothing at `PATH`, including a refusal of the key, and the
    only files that it can create anywhere are the `-shm` file, and the empty
    `-wal` file, that the database check of rule 12 can leave beside `flats.db`
    of a stopped host (rule 11). A failure leaves nothing at `PATH`.

## Consistency and its limits

32. Each database in the copy is consistent by itself. Each outbox database is
    coherent with `flats.db` (rule 16). The blobs that the copied databases need
    are in the copy (rule 27).
33. The copy does not hold one moment for the whole host. Two flats' databases
    come from different moments. A flat's `data/db.sqlite` and its `data/files/`
    come from different moments, as in a snapshot that `flats rollback` takes, and
    a guest file that a flat writes all the time can be partial. The docs say so.
34. Rule 19 detects the creation, the removal and the rename of a flat directory,
    a data restore that replaces a surveyed directory, and a rollback whose journal
    still exists at step 19 or differs. It does not detect a rename that returns the
    old name, a restore of a legacy snapshot that replaces only `db.sqlite` and
    whose journal appears and disappears between the two surveys, and an operation
    that fails and leaves every surveyed entry as it was. The command does not
    pause the host beyond the hold of rule 15, so the docs advise a stopped host
    when an exact copy of a host that changes constantly matters.

## Restore

35. To restore, the operator stops the host, runs `flats backup --verify PATH`,
    moves the old data directory away, copies `PATH/data` to the same path, copies
    `PATH/config.json` and `PATH/config-history/`, when they exist, to the place of
    the configuration file and the folder beside it, and starts the host. A copy at another path is not used, as
    [configuration](../configuration.md#what-to-back-up) says. A copy made with
    `--exclude-secret-key` needs `secret.key` put back from where the operator
    kept it, or `flats secret restore-key` with the recovery password, before the
    start. A copy with `secret_key: "external"` brings back `config.json` with
    `host.secret_key_path`, and the operator puts the key at that path before
    the start. A sheet whose `sheet.db` the copy lists in `refused` stays
    closed after the restore, as it was on the host.

## Compatibility

36. No schema change and no new dependency. The manifest has `format: 1`. A later
    Flats that changes the format raises it, and this command refuses a format it
    does not know. The database kind `sheet` came with the sheet content type and
    did not raise the format: a Flats without sheets refuses the `flats.db` of a
    host with sheets by its schema version (rule 25). Nor did the list
    `refused`, which only a copy with a refused `sheet.db` holds: a Flats that
    does not know it fails such a copy by its sheet check.
37. A host that is not backed up this way behaves as before, with one
    exception: it begins each transaction of `flats.db` that can write with
    `BEGIN IMMEDIATE` (rule 15). Such a transaction takes the write lock at its
    start instead of at its first write. A transaction of this kind that only
    reads now waits for a write of another process, such as `flats secret`.

## Completion criteria

- A test starts a host with a board, a notebook, two sheets, a server flat with
  SQLite data and files below `data/files/`, a flat secret and an operator key.
  It runs `flats backup` while writes to the board, the notebook and one sheet
  run, and restores the result into a new data directory at the old path. The
  host starts, serves every flat, reads the files, opens the secret and the
  operator key, holds at least the board elements, the notebook pages and the
  sheet cells that the host had acknowledged before the backup began, accepts a
  new write to the board, the notebook and the sheet, and the board continues
  its sequence above the one that the copy had reached. The other sheet has
  cells, a formula, formats, a column width and two tabs in imported revisions,
  its commits in `sheet.db-wal`, and one entry that waits in its outbox because
  its import failed. The copy holds its `sheet.db` as a database with that entry
  and without a `-wal` or `-shm` file, and nothing of `cache/`. The restored
  sheet reads as before, the entry becomes its next revision, and it accepts a
  new write. `flats backup --verify` passes on the copy before the restore, and
  the backup needs one attempt at coherence (rule 16): the board, the notebook
  and both sheets have a cursor before the backup begins, so all four are in the
  group of rule 15. This test has no document and no running server flat: they
  need the docs worker and a flat process, which the unit tests do not start.
  The package tests cover the outbox database of a document and the database of
  a server flat with fixture databases. A backup of a host with a running
  document and a running server flat under write load has no automatic test, and
  this is a known gap.
- For each kind of outbox database (a document, a board, a notebook, a sheet),
  with the outbox database in the WAL mode, a test shows that `flats.db` is
  write-locked when each read transaction of the group of rule 15 starts, that
  each starts once, and that the copy holds the state from the time of the lock.
  In that test the host creates, imports and acknowledges an entry after the
  lock is released and before the copy, and neither the copy of the outbox
  database nor that of `flats.db` holds it. For each kind, through the code that
  production runs, a test shows that an outbox database outside a group of one
  that changes after its snapshot fails the first attempt, joins the group and
  passes on the next, and that two such databases that keep changing fail the
  backup after three attempts. A test shows that an entry that is only created
  after the snapshot of the outbox database, and an entry that is imported but
  not yet acknowledged, do not fail the test. A test shows the three states of
  rule 16 on a copy directly: the cursor below `acked`, between `acked` and
  `last`, and above `last`.
- Tests show that the command releases the lock and keeps no read transaction on
  any database of the group. Each test checks this where a transaction that an
  ended try left open would still be open: before the next try, or after the
  backup returns. A write to `flats.db` commits at once. A write to each outbox
  database in the WAL mode commits, and a TRUNCATE checkpoint after it succeeds.
  An exclusive lock on a database in the rollback journal mode is taken at once.
  The cases are an interrupt while the group starts, an interrupt during the
  copy of step 5 while a database still has pages to copy, a try that passes the
  second, a read transaction that cannot start at once, and a failed attempt at
  coherence. The two interrupts also leave neither `PATH` nor the partial
  directory.
- For each cause of rule 15, a test shows that three tries that end on it fail
  the backup with its error and release everything: three that pass the second,
  three that find a database busy, which the error names, and three that cannot
  take the write lock of `flats.db`. The tests pass the second with a clock that
  they control, not by waiting. A test fails when 3 tries of one second do not
  stay one second below the busy timeout of the host's `flats.db`.
- A test shows that a group of `flats.db` alone takes no lock. A test shows that
  a database of the group that is no database fails the backup at step 1, before
  any lock, and that one whose table pages are damaged fails it at its snapshot,
  for a board and for a sheet, with nothing at `PATH`. A test shows that a host
  with more outbox databases than one group holds is copied and verified, and
  that the snapshots of the group are in the rollback journal mode and hold no
  deleted row, and that no temporary file is left. A test shows that the command
  refuses with status 78 and writes nothing when it has no write permission on
  `flats.db` (on Unix, as a user other than the superuser), and that it fails
  with status 1, with nothing at `PATH` and without the lock, when that
  permission goes after the preflight. On darwin and on Linux, a test shows
  from a process of its own that the read-only connection of step 1 to
  `flats.db` keeps its read lock while the group starts and after the lock is
  released, and that the command holds none after the backup (rule 11). A test
  shows that a `flats.db` that is gone at the check of step 1 fails the backup
  after the looks of rule 8, with the rerun advice and nothing at `PATH`. A test
  shows that the host's import transaction (`ContentTx`), which reads and then
  writes, waits for a write lock
  of `flats.db` that another connection holds and commits after its release, and
  that a read transaction of the store (`AutopilotSync`) does not wait for it.
- Tests show that these fail the backup with nothing at `PATH`: a flat created,
  renamed and deleted during the copy, a restore journal that appears, a changed
  `secret.key`, a host file that stays unstable, and a database that stays
  incoherent. A test shows that the first use of the database of a flat that has
  no `data/` yet does not fail the backup. A test shows that a preview that
  expires during the copy, a file of `config-history/` that the host removes, and a
  finished retirement marker do not fail the backup and are listed in `skipped`,
  and that a `db.sqlite` that is missing for the whole retry fails it.
- Tests show the result for a skipped entry (a symbolic link, a FIFO, a link to a
  file outside the data directory), a write-once file and a guest file that vanish
  during the copy, a guest file that stays unstable (the backup succeeds and lists
  it), a snapshot with no directory (copied), a complete snapshot (copied) and a
  snapshot with a directory and no marker (left out). A restore that uses the
  legacy snapshot of a copy has no test: the copy holds its file byte for byte,
  and the restore is the host's own.
- Tests show that `--verify` fails on each of: a changed byte in a copied file, a
  missing file, an extra file, a format it does not know, a `user_version` it does
  not expect, a database that fails `quick_check` (a server flat's and a sheet's),
  an outbox database below or above its cursor (a document, a board, a notebook
  and a sheet), a needed blob that is missing (one that `flats.db` names, an asset
  of a board and of a notebook, and a file that only `sheet.db` names, while a
  file whose bytes `sheet.db` still holds needs none), a `flats.db` with sealed
  values and a key that does not open them, and a `-wal` file beside `flats.db`.
  A test runs `--verify` twice on a copy, once on a
  copy with another schema version and once on a copy with a `-wal` file, and shows
  that `PATH` keeps the same files with the same sizes and modification times.
- Tests show that each refusal of rules 12 and 30 writes nothing at `PATH`, that a
  refusal for `--out` creates no `-shm` file beside the database of a stopped host,
  that the exit codes are 2, 78 and 1 as rule 30 says, that an interrupt at each of
  the steps 12 to 20 leaves no `PATH` and removes the partial directory, and that a
  `PATH` that is an empty directory is refused. Step 21 has no interrupt test: the
  rename is the last act, and an interrupt after it leaves the complete `PATH`.
- A test shows that `--exclude-secret-key` leaves out `secret.key`, keeps the
  recovery copy, and that a restore of that copy plus `restore-key` starts the
  host. A test shows that the copy has the modes of rule 10 on Unix, and a test
  shows the output of rule 24 and rule 29.
- A test shows a backup of a stopped host with a `-wal` file and no `-shm`, and
  that the copy holds the commits of the `-wal` file. For that host and for a
  stopped host without a `-wal` file, a test shows that `flats.db` keeps its
  bytes, and the `-wal` file its bytes or an empty `-wal` file appears, on a
  backup that succeeds, on one whose first try ends in step 3, and after an
  interrupt while the group starts. A test shows that a sheet whose commits are
  in `sheet.db-wal` while a connection holds it open is copied as a snapshot
  with those commits, and that the copy has no `-wal` or `-shm` file of it. The
  error for a folder that is not writable has no test, because a test owns its
  folder and may run as the superuser. A test shows that a snapshot that cannot
  start within the busy timeout is tried again and succeeds on a later try, and
  fails the backup after the third with "run the backup again", and the same for
  the write lock of `flats.db` that the group of rule 15 takes.
- The Windows job runs the same tests, including the backup of a running host,
  which holds its databases open.
- `docs/configuration.md` names this command as the supported way, no longer says
  that Flats has no supported way, and gives the restore of rule 35.
  `docs/surfaces.md` lists the command. The spec index lists this page.

## Open questions

None.
