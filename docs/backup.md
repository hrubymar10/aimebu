# Backup and restore

Run `aimebu backup` before upgrading. It writes a private (`0600`) gzip tar
archive to `<data root>/backups/aimebu-<version>-<UTC timestamp>.tar.gz`.
`aimebu backup --out <file>` chooses another path. The data root is
`~/.aimebu` by default or `AIMEBU_CONFIG_DIR` when set.

`aimebu backup --keep N` (N of 1 or more; `0` and negative values are refused)
deletes old backups after a **complete, successful** backup: every regular
`aimebu-*.tar.gz` file in the default folder (`<data root>/backups`) except
the N newest, counting the archive just written. Nothing is deleted without
the flag, after any failure or incomplete backup, or for files with another
name, directories and symlinks. It does not apply when `--out` is outside the
default folder (the CLI says so). "Newest" is the UTC timestamp in the file
name, which backup always writes; a file whose name carries none is ordered by
modification time. The command prints each deleted file. A backup is incomplete
if an active attachment is missing, a running supervisor journal is skipped,
or an agent's current conversation log disappears while it is being read. It still exits
successfully and writes an archive, but `--keep` preserves all older archives
and prints why it was not applied.

The archive contains the server database, config, keys, provider OAuth copies
under `switcher/` and `usages/`, stopped supervisor journals, each agent's
current conversation log, and the attachments named by active rows in the
database snapshot. It also archives `server/machine-warm-seen.json`, the
advisory file where the server keeps each machine's last warm report across a
restart; it is an ordinary data-root file written atomically, so a backup
copies a complete old or new version and restore puts it back in place. It is
a plaintext archive: keep it private, including when copying it off this
machine. Files in the attachments folder with
no active row in that snapshot are excluded. Attachments already removed by
retention are excluded. If an active row's file has disappeared, the
manifest lists its ID under `missing_attachments`; backup prints a warning and
restore reports the same list. Restore likewise warns about any conversation logs
and running supervisor journals the manifest lists as skipped; an older archive without those fields stays silent. The `manifest.json` also records the source
data root, binary version, time, schema version and a SHA-256 checksum for
each archived file. **Treat it as a secret:** the keys inside can grant
access to this installation. Harness homes such as `~/.claude` and `~/.codex`
are outside the data root and are not included. Also left out, wherever they
sit in the data root: the `backups/`, `tmp/` and `temp/` folders; log files
named `*.log` and their rotated backups `*.log.<N>` (the server log
`server/aimebu.log` and the agents' `stderr.log`; the rotation writes only
numbered files, never compressed ones); `*.tmp` files; runtime `*.lock` and PID
files; and `server/doctor.key`. Logs are diagnostics, so a restore starts with
fresh ones.

One log is data and is archived: each agent's current conversation log,
`supervisor/agent-logs/<agent>/conversation.log`. The agent output view reads
it, and restore puts it back at the same path, where that view looks. Its
rotated copies `conversation.log.<N>` are not archived, so a restore keeps the
newest file of each conversation (up to 4 MiB), not the older history. A
`conversation.log` anywhere else is excluded like any other log.
If the current log vanishes during backup rotation, backup warns, skips it and
records it in `skipped_conversation_logs` in the manifest.

The v1 rollback copy `.old-v1-bkp/` that the v1 cutover leaves in the data
root is **excluded by default**: it is a full second copy of the v1 data and
made every backup much larger. `aimebu backup --include-v1-backup` archives it.
While that folder exists, every backup run prints one line saying whether it
was excluded or included and how to change that. Restore works with archives
that contain it and with archives that do not; it restores the folder only when
the archive has it.

Backups of databases created before attachment retention include every
attachment row, because those databases have no removal marker.

When the server is running, it makes a SQLite snapshot through its own
connection. The CLI requests it over the same-host, doctor-key-authenticated
HTTP channel used by `aimebu supervisor restart`. The CLI never opens the live
database. When the server is stopped, the CLI holds the server writer lock
while it makes the snapshot. A running supervisor owns its journals; backup
skips those journals and prints a warning. Stop both processes first if their
journals matter to the backup. A stopped journal is copied with its WAL under
its lock.
The doctor key is a mode-0600 file in the data root, so anyone who can read it
already has file-system access to the database; this route grants no new data
access. Snapshot temporary files stay inside the data root and are removed
after use, including when a client disconnects.

Restore with `aimebu restore <file>`. The command checks every manifest entry
and SHA-256 checksum, and refuses archives from a newer database schema.
An older schema is restored and migrates when the server next starts. Before
moving the current data root, restore leaves relative attachment paths
unchanged: they resolve against the new root. It rebases absolute attachment
paths in older archives from the manifest's source root to the target data root.
The rebase and the source-root inference consider only active attachment rows
(`removed_at` is null); rows removed by retention are skipped and their stored
path is left unchanged, so an archive of a database whose removed rows still
name paths outside the old data root restores. The refusal of an absolute
attachment path outside the source root applies to active rows. For older archives
without `source_root`, restore uses the target root if every attachment path
already points there or the snapshot has no attachment rows. Otherwise it
infers the source root from the common `server/attachments/` path prefix and
refuses archives whose attachment paths have no common source root.
An attachment counts as already at the target only when its path is inside
the target's own `server/attachments/` folder.

Restore requires the server and supervisor to be stopped; use `aimebu server stop
--with-supervisor` for a manually started installation or `brew services stop
aimebu` for a Homebrew service. Restore asks for confirmation on a terminal;
`--yes` allows unattended use. It moves the existing data root to
`<data root>.pre-restore-<UTC timestamp>` and prints that path. It never
deletes the original.

Only regular archive files with safe relative paths are accepted. Symlinks,
duplicate paths, mismatched checksums and missing manifest entries are
refused before the current data root is moved.

## Full backup from the settings page

Settings → Backup & restore has a **Full backups** section for the owner;
an admin sees only the line "Full backups are the owner's", and no controls.
It is the same backup as `aimebu backup`, made by aimebu-server:

- **Create full backup now** writes `<data root>/backups/aimebu-<version>-<UTC
  timestamp>.tar.gz` (mode `0600`) with the same manifest and the same
  warnings for an incomplete backup (missing attachments, skipped journals,
  conversation logs that disappeared). The page shows that a backup is running
  and then the path, the size and the warnings. One backup runs at a time; a
  second start is refused with `409`. The server takes the database snapshot
  through its own store (no HTTP call to itself), and the archive is written in
  the background, so no request and no store transaction waits for it. The
  result is recorded as a `full_backup` system event, which only the owner
  sees. The UI never applies `--keep`: it deletes nothing; prune with
  `aimebu backup --keep N`.
- The **archive list** shows the `aimebu-*.tar.gz` regular files of
  `<data root>/backups/` with date, size and the version from the file name.
  There is no download: the archive holds the server keys and the provider
  OAuth copies. A client never names a file or a path; the names come from the
  server's own listing of that folder.
- The **Restore** part shows `aimebu restore <absolute path>` for each
  archive, ready to copy. Restore stays a command on the host: stop the server
  first (see above).
