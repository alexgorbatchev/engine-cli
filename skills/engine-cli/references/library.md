# Engine CLI library command reference

`library verify`, `refresh`, `backup` (including `--list`), `restore`, and `prune` write their reports to stdout in both human and agent modes. Progress, safety-backup notices, and errors go to stderr. `verify --json` writes one JSON report to stdout.
A result or `operation_id` output failure can occur after a durable change. Inspect `library history` before retrying a mutation. A partial refresh retains its available report on stdout and returns its mutation error; if publishing that report or operation ID also fails, the command preserves both error causes. Use the recorded operation ID for a reviewed, exact-change Undo.
- `engine-cli library` Aliases: `lib`, `db`.

- `engine-cli library fixture`

  Capture offline Desktop evidence for private review. This command group does not open the selected live library.

- `engine-cli library fixture capture --before <offline-folder> --after <offline-folder> --out-dir <new-directory> [--json]`. Flags: `--json` (bool, default `false`) (print the private file inventory as JSON).

  1. Quit Desktop and finish copying the offline handover, retaining every database and sidecar. Do not use active library directories.
  2. Run capture with separate before/after folders and a new output directory outside both inputs. It archives regular files through retained read-only handles, refuses descendant links and unknown database sidecar names, and checks complete input identities and hashes before and after inspection.
  3. Inspect the private archive, recovered standalone snapshots, typed table exports and `row-changes.json`. SQLite recovery runs only on distinct working copies. Raw text/blob values use base64 with their original SQL storage types; NULL and empty values remain distinct. Invalid UTF-8 filenames or schema metadata are refused rather than replaced during JSON encoding. Row comparisons cover native Smartlist, Playlist and PlaylistEntity identities without evaluating Smartlist rules.
  4. Review privacy before publishing extracted golden fixtures. Output is private raw evidence, not sanitized data. Screenshot evaluation and expected memberships require separate review. A failed capture retains incomplete output; preserve it and use a different new directory after resolving the failure.

  This observes an explicitly offline handover; matching observations do not guarantee a coherent live copy. It never registers inputs, enrolls companions, creates normal library backups or records Undo. No source database is opened by SQLite.

  The HTTP equivalent is `POST /v1/operations/library.fixture.capture` with required string parameters `before`, `after`, and `out_dir`. It uses the same capture primitive without a selected library. Its catalog effect is `read`; output writes serialize through the API write queue while source access retains a shared read token. Monitor and cancel it through ordinary job endpoints. Queued cancellation creates no output; later cancellation or failure retains incomplete private output. Handle `fixture_capture_invalid_input`, `fixture_capture_input_changed`, `fixture_capture_output_exists`, and `fixture_capture_failed` with the safe guidance in the HTTP reference; native cancellation, permission, timeout, and missing-file causes keep their existing codes.

  - `--before` (string; default ``; required): offline folder before Desktop edits.
  - `--after` (string; default ``; required): offline folder after Desktop edits.
  - `--out-dir` (string; default ``; required): new private output directory; existing paths are refused.

- `engine-cli library backup [path]`. Flags: `--label` (string, default empty); `--list` (bool, default `false`); `--out-dir, -o` (string, default empty); `--reason` (string, default empty).

  Each backup records its label, reason, kind and creation time in backup.json. The list prints them newest first.

- `engine-cli library create <path>`. Flags: `--json` (bool, default `false`); `--state-db` (string, default empty).

- `engine-cli library delete <path>`. Flags: `--confirm-path` (string, default empty); `--delete-media` (bool, default `false`); `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--keep-shared` (bool, default `false`); `--plan-token` (string, default empty); `--state-db` (string, default empty).

- `engine-cli library discover [path...]`. Flags: `--json` (bool, default `false`); `--state-db` (string, default empty).

- `engine-cli library entity`

- `engine-cli library entity list`. Flags: `--json` (bool, default `false`).

- `engine-cli library history`

- `engine-cli library media`

- `engine-cli library media aggregate <path>`. Flags: `--confirm-path` (string, default empty); `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--mode` (string, default empty); `--plan-token` (string, default empty); `--shared-mode` (string, default empty); `--state-db` (string, default empty).

- `engine-cli library move <path>`. Flags: `--confirm-path` (string, default empty); `--destination` (string, default empty); `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--plan-token` (string, default empty); `--state-db` (string, default empty).

- `engine-cli library preferences`

- `engine-cli library preferences list`. Flags: `--json` (bool, default `false`); `--state-db` (string, default empty).

- `engine-cli library preferences update <path>`. Flags: `--hidden` (bool, default `false`); `--json` (bool, default `false`); `--name` (string, default empty); `--state-db` (string, default empty).

- `engine-cli library prune`

  Deletes unused artwork rows and cache files, and the `PerformanceData` and `PreparelistEntity` rows of tracks that no longer exist. It applies at once; for a preview, use the HTTP `library.prune` dry run. `library undo` restores what it removed.

- `engine-cli library refresh`

- `engine-cli library register`. Flags: `--json` (bool, default `false`); `--new-copy` (bool, default `false`).

- `engine-cli library restore <path>`. Flags: `--dry-run` (bool, default `false`); `--plan-token` (string, default empty).

  Overwrites target Engine Library databases and Artwork/ cache with files from specified snapshot directory.
  An outdated plan token fails with `restore_plan_stale` and changes nothing.

- `engine-cli library tag-copies`

  Fold the copies that tag and artwork edits made before they wrote in place. Accepts no positional arguments and inherits the root library selection and protection flags.

- `engine-cli library tag-copies repair`. Flags: `--dry-run` (bool, default `false`) (review without changing anything); `--json` (bool, default `false`) (print the structured result to stdout); `--plan-token` (string, default empty) (apply only the review that returned this token).

  Find tracks stored as `<name>-upgraded-<digits>.<ext>` and fold each back to `<name>.<ext>`. Run `--dry-run` first: it reads only and returns `folds` (each with `track_id`, `title`, stored `from` and `to`, `replaces_original` and the unused intermediate copies it `removes`), `skipped` with a reason code (`tag_copy_audio_differs` for Upgrade audio replacements, `tag_copy_original_in_use`, `tag_copy_missing`), `can_apply` and `plan_token`. Only copies whose compressed audio matches the original fold. Then apply with `--plan-token`: a changed library refuses with `tag_copies_stale`, an empty plan with `tag_copies_none`. Close Desktop first. One Undo restores every copy, original and stored path.

- `engine-cli library smartlist-repair`

  Review, repair, or recover damaged smart playlists. Each child command accepts no positional arguments and inherits the root library selection and protection flags.

- `engine-cli library smartlist-repair preview`. Flags: `--json` (bool, default `false`) (print the structured review to stdout; progress remains on stderr); `--state-db` (string, default empty) (library-preference state file; empty selects the XDG state default described in the main skill).

  Read the native saved Smartlist links and retained history without changing them. The review returns `plan_token`, `reconnected`, `removed`, `amended_deletes`, and `rows`. Each row contains `uuid`, `name`, `action` (`reconnect` or `remove`), and an optional `delete_entry_id`. Human output names each affected Smartlist; agent output uses compact fields. Rules remain opaque and unchanged.

- `engine-cli library smartlist-repair apply`. Flags: `--json` (bool, default `false`) (print the structured result to stdout); `--plan-token` (string, default empty) (required exact token from preview); `--state-db` (string, default empty) (library-preference state file; empty selects the XDG state default).

  Apply the exact reviewed collection and history state. A missing or changed token fails without applying the repair. Close Desktop first. Publication retains immutable original database/history evidence before changing targets. Reconnected links and removed rows that no earlier deletion caused receive the repair's own Undo operation, which puts them back as the repair found them, still damaged. A removal attributable to an original deletion instead updates that deletion's Undo, so one Undo restores its folder and saved Smartlists together; `undo_coverage` does not count it, and a repair of only such rows records no operation of its own. Healthy collections have no repair to publish. This operation owns its recovery evidence rather than creating an ordinary safety-backup snapshot; `--no-backup` does not disable that evidence.

  Ordinary protected collection edits publish an applied automatic repair before their own backup and mutation. Human and agent modes name the repaired rows on stderr; `--progress-json` emits a `smartlist_repair` event there. The requested command retains its original stdout result. A later failure or cancellation does not undo the completed repair. Treat any `repair_undo_id` as separate from the requested operation’s Undo ID. Healthy collections emit no repair outcome. HTTP jobs retain this outcome in the optional `smartlist_repair` field, independently of their ordinary result and history ID. Native names and UUIDs are quoted in terminal output.

  The result adds `applied` and optional `undo_id` to the review fields. A reconnect operation also reports `operation_id` on stderr. A successful removal need not have an Undo ID.

- `engine-cli library smartlist-repair recover`. Flags: `--json` (bool, default `false`) (print the structured recovery result to stdout); `--state-db` (string, default empty) (library-preference state file; empty selects the XDG state default).

  Close Desktop, then explicitly roll back an interrupted publication. Recovery validates the native library identity, all retained original and staged images, referenced historical databases, and every current target before restoring any target. Changed or missing evidence refuses recovery; retain it for investigation. The result contains `rolled_back` and `restored_targets`. A completed repair or absent pending repair returns false and zero. Recovery retains the original evidence and completion marker.

  1. Run `engine-cli -l "/music/Engine Library" library smartlist-repair preview --json` and review every named reconnect/removal.
  2. Apply with `engine-cli -l "/music/Engine Library" library smartlist-repair apply --plan-token "<reviewed-token>" --json`. A stale review requires another preview.
  3. For `smartlist_repair_pending`, run `engine-cli -l "/music/Engine Library" library smartlist-repair recover --json` before reviewing again. `smartlist_repair_ambiguous` requires investigating conflicting native history rather than choosing a guessed folder.

- `engine-cli library sync`. Flags: `--conflict` (string, default `error`); `--dry-run` (bool, default `false`); `--from` (string, default empty); `--json` (bool, default `false`); `--map-playlist` (stringSlice, default `[]`); `--media` (string, default `changed`); `--mirror` (bool, default `false`); `--plan-token` (string, default empty); `--playlist-id` (int64Slice, default `[]`); `--playlist-ref` (stringSlice, default `[]`); `--root` (bool, default `false`); `--to` (string, default empty).

  Root previews resolve source Smartlist links from retained native history and report unresolved rows as source omissions. They never repair the source. Playlist-only scope does not copy source Smartlists. Both scopes validate retained destination Smartlists against the final mapped playlist layout and sibling order. Unresolved links or collisions refuse application. Preview also checks the final saved rows against the destination's declared Smartlist table constraints in isolated memory; duplicate names in the same folder whose stored name and parent path are both non-NULL are structural conflicts, regardless of the conflict winner option. Rules remain opaque and unchanged.

  Source reads leave database rows, history, and media unchanged. SQLite may create WAL/SHM coordination files beside a database; if the source does not permit the required coordination access, observation fails without repairing it. Application validates an initial preview before destination history enrollment, then revalidates under destination ownership before repair or backup.

  Plain and JSON summaries separate ordinary Smartlist additions/updates/removals, source reconnections/omissions, and prerequisite destination reconnections/removals. Read each change's label and action before applying. Source-only interpretation does not create an Undo entry. Destination repair occurs before the sync snapshot, so Undo of sync retains that preceding repair. A changed source row or history evidence invalidates the preview token before destination repair or backup. Native trigger changes to the reviewed final Smartlist rows or graph roll back the sync transaction.

- `engine-cli library undo [id...]`. Flags: `--dry-run` (bool, default `false`); `--exclude` (stringArray, default `[]`); `--force` (bool, default `false`); `--keep-later` (bool, default `false`); `--plan-token` (string, default empty); `--state-db` (string, default empty).

  A dry run prints each record, counts of updated, restored and removed tracks,
  playlists and memberships, one `change:` line per row with its entity selector,
  the files and moves it restores, each `conflict:` with the later operation that
  made it, `blocked` (a conflict that keeping later edits cannot resolve, such as
  a moved file that changed), and `plan_token`. Pass a printed entity selector to
  `--exclude` to keep that row as it is now, or append `#<field>` to keep one
  field; the dry run must use the same exclusions as the apply. An outdated token
  fails with `undo_plan_stale` and changes nothing.

  Failed or cancelled operations that leave their captured state unchanged, with no
  recorded moves, relocation, or pending recovery, do not replace the latest undo
  target. Partial database or file changes, recorded file moves, library relocation,
  and pending recovery retain their history records; inspect history before
  retrying or undoing a failed operation.

- `engine-cli library verify`. Flags: `--json` (bool, default `false`).

  Audits Track, Playlist, PlaylistEntity, and AlbumArt tables in Database2/m.db for audio that is missing on disk, on an attached volume that is not mounted, or cannot be opened, fileBytes mismatches, unresolved native membership origins, missing album art, and empty playlists. Membership origins resolve by both origin database UUID and track ID, independently of the local track row ID. Audio paths resolve as playback resolves them: relative to the library folder, or as stored when absolute. `missingOnDiskCount` counts absent files only; `volumeNotMountedCount` and `audioUnreadableCount` count the other two (`missing_files`, `files_on_unmounted_volumes` and `unreadable_files` in agent output). Do not relocate or remove tracks on an unmounted volume; mount it and check again. Unreadable tables, membership rows, or invalid playlist chains fail with `library_verify_incomplete`; no partial report or automatic repair is returned. Cancellation retains its cancellation or timeout classification. This read-only operation does not create a safety snapshot or Undo entry.

  With `--json`, stdout contains exactly one JSON report in human and agent modes; progress stays on stderr, including JSON-line events with `--progress-json`. A completed audit exits successfully even when `isHealthy` is false. An incomplete audit returns an error without a report, and an output-write failure also fails the command.
