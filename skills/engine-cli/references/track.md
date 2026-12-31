# Engine CLI track command reference

- `engine-cli track`

- `engine-cli track add <path...>`. Flags: `--analyze` (bool, default `false`); `--bpm-range` (string, default `88-175`); `--move` (bool, default `false`); `--to-playlist` (string, default empty).

  Requires FFprobe to decode an audio frame before moving the source or writing its collection record. Empty, malformed, unreadable, and non-audio files return `track_not_audio`; an unavailable FFprobe returns `tool_unavailable`. Valid silent audio is accepted. Admission checks the first second of selected audio and does not verify the entire recording.

- `engine-cli track analyze <tr|id|path...>`. Flags: `--bpm` (bool, default `false`); `--bpm-range` (string, default `88-175`); `--grid` (bool, default `false`); `--json` (bool, default `false`); `--key` (bool, default `false`); `--missing-only` (bool, default `false`).

- `engine-cli track artwork`

- `engine-cli track artwork embed [path|identifier...]`. Flags: `--auto-install` (bool, default `false`); `--artwork` (string, default empty); `--json` (bool, default `false`); `--path` (string, default empty); `--paths` (stringSlice, default `[]`); `--staging-id` (string, default empty); `--staging-ids` (stringSlice, default `[]`).

- `engine-cli track artwork import [identifier...]`. Flags: `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--plan-token` (string, default empty).

  Review first with `--dry-run`: each track reports whether its file has a cover, whether it replaces the library's cover or already matches it, and the plan token. Apply with `--plan-token <token>`; a file or cover that changed since the review refuses with `artwork_import_plan_stale`. The audio files are only read. One undo restores every library cover the import changed.

- `engine-cli track artwork normalize`

- `engine-cli track batch`

- `engine-cli track batch capitalize <tr|id|path...>`. Flags: `--dry-run` (bool, default `false`); `--fields` (stringSlice, default `[]`); `--json` (bool, default `false`); `--language` (string, default empty); `--plan-token` (string, default empty); `--recipe` (string, default empty).

- `engine-cli track batch find-replace <tr|id|path...>`. Flags: `--dry-run` (bool, default `false`); `--fields` (stringSlice, default `[]`); `--find` (string, default empty); `--json` (bool, default `false`); `--match-case` (bool, default `false`); `--mode` (string, default `literal`); `--plan-token` (string, default empty); `--replacement` (string, default empty).

- `engine-cli track batch transform [tr|id|path...]`. Flags: `--dry-run` (bool, default `false`); `--exclude` (string, default empty); `--json` (bool, default `false`); `--keep-as-written-add` (stringSlice, default `[]`); `--keep-as-written-remove` (stringSlice, default `[]`); `--library` (bool, default `false`); `--plan-token` (string, default empty); `--playlist` (int64, default `0`); `--steps` (string, default empty).

- `engine-cli track batch update <tr|id|path...>`. Flags: `--album` (string, default empty); `--artist` (string, default empty); `--comment` (string, default empty); `--composer` (string, default empty); `--dry-run` (bool, default `false`); `--genre` (string, default empty); `--json` (bool, default `false`); `--key` (string, default empty); `--label` (string, default empty); `--plan-token` (string, default empty) (Apply only the exact reviewed plan; without it the edit applies at once); `--rating` (int64, default `0`); `--remixer` (string, default empty); `--title` (string, default empty); `--year` (int64, default `0`).

  Review first with `--dry-run`: it lists each changed field as before -> after, names selectors that match no track, and prints a plan token. Applying with identical options and `--plan-token` writes exactly that review and refuses with `metadata_edit_stale` once the tracks change. Without a token the edit applies at once. Only changed fields are written; one undo restores the batch.

- `engine-cli track candidates <query>`. Flags: `--auto-install` (bool, default `false`); `--confirm-fingerprint` (bool, default `false`); `--js-runtime` (string, default empty); `--json` (bool, default `false`); `--min-bandwidth-khz` (float64, default `0`); `--no-cache` (bool, default `false`); `--skip-metadata` (bool, default `false`); `--skip-verify` (bool, default `false`); `--sources` (string, default empty).

- `engine-cli track cue`

- `engine-cli track cue clear <tr|id|path>`. Flags: `--json` (bool, default `false`); `--revision` (string, default empty); `--slot` (string, default empty).

- `engine-cli track cue inspect <tr|id|path>`. Flags: `--json` (bool, default `false`).

- `engine-cli track cue set <tr|id|path>`. Flags: `--color` (string, default empty); `--json` (bool, default `false`); `--name` (string, default empty); `--position` (float64, default `0`); `--revision` (string, default empty); `--slot` (string, default empty).

- `engine-cli track custom-tags`

- `engine-cli track custom-tags batch-inspect`. Flags: `--json` (bool, default `false`); `--tracks` (stringSlice, default `[]`).

- `engine-cli track custom-tags batch-update`. Flags: `--add` (stringSlice, default `[]`); `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--plan-token` (string, default empty); `--remove` (stringSlice, default `[]`); `--revision` (string, default empty); `--tracks` (stringSlice, default `[]`).

- `engine-cli track custom-tags inspect <track>`. Flags: `--json` (bool, default `false`).

- `engine-cli track custom-tags list`. Flags: `--json` (bool, default `false`).

- `engine-cli track custom-tags update <track>`. Flags: `--json` (bool, default `false`); `--revision` (string, default empty); `--values` (stringSlice, default `[]`).

- `engine-cli track color`

  Manage library-local track colors independently of custom tags and embedded audio tags.

- `engine-cli track color list`. Flags: `--json` (bool, default `false`).

  Read assigned live tracks, the current color revision and the count of unavailable native origins. Reading never creates or repairs color storage.

- `engine-cli track color inspect <track>`. Flags: `--json` (bool, default `false`).

  Read one selected track's color and current revision. An empty color means unassigned.

- `engine-cli track color update <track> --revision <revision> --color <color>`. Flags: `--color` (string, default empty) (Required color; explicit empty clears it); `--revision` (string, default empty) (Required current color revision); `--json` (bool, default `false`).

  Use the revision from list or inspection. Colors use `#RRGGBB`, accepted case-insensitively and returned uppercase; explicit `--color=` clears the saved color. Whitespace is invalid. Writes are Desktop-protected, snapshotted and undoable. An unchanged color is rejected with `color_no_changes` before backup or history; reload after a stale revision instead of replaying the old command.

- `engine-cli track color batch-update --tracks <track...> --revision <revision> --color <color> --dry-run`. Flags: `--tracks` (stringSlice, default `[]`); `--color` (string, default empty); `--revision` (string, default empty); `--dry-run` (bool, default `false`); `--plan-token` (string, default empty); `--json` (bool, default `false`).

  Review one color for 1–500 selected tracks, or `--color=` to clear theirs: the review lists each track's color before and after and returns a plan token. Apply the same options without `--dry-run`, supplying its exact `--plan-token`. Preview is read-only; apply is Desktop-protected, snapshotted and one undoable change. A changed selection, color or revision requires a new review (`color_plan_stale`); a plan that changes nothing is rejected with `color_no_changes`.

- `engine-cli track color reconcile --revision <revision> --dry-run`. Flags: `--revision` (string, default empty) (Required current color revision); `--dry-run` (bool, default `false`) (Review without changing the library); `--plan-token` (string, default empty) (Exact review token required for apply); `--json` (bool, default `false`).

  Review colors retained for origins removed outside Engine CLI. Apply the same revision without `--dry-run`, supplying its exact `--plan-token`. Preview is read-only; apply is Desktop-protected, snapshotted and undoable. A stale plan requires a new review. A zero-removal apply is rejected with `color_no_changes`; browsing never silently prunes assignments.

- `engine-cli track duplicate`

- `engine-cli track duplicate inspect <id...>`. Readable copies include their current file content digest as `sha256`

- `engine-cli track duplicate list`. Flags: `--json` (bool, default `false`); `--type` (string, default `all`).

- `engine-cli track duplicate merge <id...>`. Flags: `--keep` (int64, default `0`); `--keep-ref` (string, default empty); `--performance-from` (int64, default `0`); `--performance-from-ref` (string, default empty).

- `engine-cli track duplicate scan`. Flags: `--ids` (int64Slice, default `[]`); `--json` (bool, default `false`); `--refs` (stringSlice, default `[]`).

- `engine-cli track fetch <query>`. Flags: `--auto-install` (bool, default `false`); `--candidate-url` (string, default empty); `--confirm-fingerprint` (bool, default `false`); `--import` (bool, default `false`); `--js-runtime` (string, default empty); `--json` (bool, default `false`); `--min-bandwidth-khz` (float64, default `0`); `--no-cache` (bool, default `false`); `--selection-token` (string, default empty); `--skip-metadata` (bool, default `false`); `--skip-verify` (bool, default `false`); `--sources` (string, default empty); `--to-playlist` (string, default empty).

- `engine-cli track grid`

- `engine-cli track grid update <tr|id|path>`. Flags: `--bar-shift` (int64, default `0`); `--double` (bool, default `false`); `--downbeat` (float64, default `0`); `--dry-run` (bool, default `false`); `--half` (bool, default `false`); `--json` (bool, default `false`); `--marker` (int, default `0`); `--marker-add` (float64, default `0`); `--marker-move` (float64, default `0`); `--marker-remove` (int, default `0`); `--reset` (bool, default `false`); `--shift` (float64, default `0`); `--tap` (float64Slice, default `[]`); `--tempo` (float64, default `0`).

- `engine-cli track inspect <id...>`. Flags: `--json` (bool, default `false`).

- `engine-cli track move <id|path> <dest-path>`

- `engine-cli track relocate`. Flags: `--from` (string, default empty); `--to` (string, default empty).

  Match an exact file path or the start of a stored path at a complete directory boundary.
  Use the stored relative spelling, including `../`; matching is case-sensitive and does not
  resolve or clean paths. Trailing directory separators are optional. Sibling names and
  occurrences later in the path remain unchanged. Relocation changes database paths and
  filenames, without moving audio files.

  Use drive letters, UNC paths or backslash-only prefixes for Windows syntax across hosts.
  Provide an explicit directory or drive root such as `D:/`; bare drive prefixes such as `D:` are refused.
  Other relative prefixes use the host's separators; slash-led prefixes use Unix syntax.
  For example, use `--from 'Music\'` on Unix to select Windows-relative records explicitly.
  Use the destination's separators for the remaining path; a bare destination inherits the
  source syntax. Unix filenames containing literal backslashes cannot be relocated into
  Windows directory paths. The old and new prefixes may overlap. All matched tracks change
  together: if one cannot, such as when another track already has its new path, none change.

- `engine-cli track rm <id|path...>`. Flags: `--delete-file` (bool, default `false`); `--state-db` (string, default empty).

  With `--delete-file`, every removed track reports what happened to its file: `deleted`,
  `not_deleted` (kept; it could not be saved for undo or deleted, or the command was cancelled),
  `shared` (kept; the tracks and libraries using it are listed), `unverified` (kept; a listed known
  library could not be read or, with none listed, an audio path could not be resolved) or `missing`.
  Agent output prints `deleted_file`, `file`, and one `shared_track_id`, `shared_with` or
  `unavailable` line per reason. Connect the drive of an unreadable library, or restore access to the
  folders of its audio, before removing the track to have its file deleted.

- `engine-cli track suggest [id|ref...]`. Flags: `--auto-install` (bool, default `false`); `--effort` (string, default empty); `--harness` (string, default empty); `--harness-config-file` (string, default empty); `--harness-config-mode` (string, default empty); `--harness-home-dir` (string, default empty); `--json` (bool, default `false`); `--model` (string, default empty); `--playlists` (stringSlice, default `[]`); `--thinking` (string, default empty); `--timeout` (string, default empty).

- `engine-cli track tags`

- `engine-cli track tags inspect [path|identifier...]`. Flags: `--auto-install` (bool, default `false`); `--json` (bool, default `false`); `--path` (string, default empty); `--paths` (stringSlice, default `[]`); `--staging-id` (string, default empty); `--staging-ids` (stringSlice, default `[]`).

- `engine-cli track tags edit --edits '<json>'`. Flags: `--auto-install` (bool, default `false`) (install missing or outdated tag tools); `--dry-run` (bool, default `false`) (review without writing); `--edits` (string, default empty) (the JSON array of per-file values); `--json` (bool, default `false`) (print the structured result to stdout); `--plan-token` (string, default empty) (write only the review that returned this token).

  Review and write embedded tags per file for collection tracks, up to 200 files. `--edits` is a JSON array of `{"identifier":"12","title":"…","artist":"…","album":"…","genre":"…","date":"…","comment":"…"}`; a missing field is kept, `""` clears it, and each file carries its own values. `"take":["artist","date"]` copies those file values into the track's own info instead (a date becomes the year); a field is either set or taken, never both. `date` takes `YYYY`, `YYYY-MM` or `YYYY-MM-DD` (`invalid_tag_date` otherwise). Run `--dry-run` first: it reads each file's current tags and returns `files` (each with `identifier`, `track_id`, `title`, `path`, `changes` of `{field,before,after}` for the fields whose value changes, and `error`/`error_code` for a file it cannot read), `changed_files`, `changed_fields`, `cleared_fields`, `changed_tracks` (with per-file `track_changes`), `can_apply` and `plan_token`. Then write with the same `--edits` and `--plan-token`: a file that changed since the review refuses with `file_tags_plan_stale`, a review with nothing to change with `file_tags_unchanged`. The write never looks anything up online, changes only the reviewed fields, rewrites each file in place, and reports `status` (`success`, `partial`, `failed` or `cancelled`), `succeeded`, `failed`, `track_ids`, `updated_tracks`, `track_info_committed` and per-file `files`. `track_info_committed` is `true` once the taken values were saved, even if the command then fails because history could not store the library's state after the write; that leaves a pending history entry, and recovering it with `library undo <id> --force` restores the earlier values. Taken values are saved together after the last file is written, so `files[].track_changes` lists only values that were saved: it is empty for a failed file and for a stopped write, and a track that only took values is listed with empty `changes` once they are saved. A stopped write keeps the files already written. A write stopped or failing between replacing a file and saving its track row keeps the new file beside the old track info and reports that file as failed. Close Desktop first. One Undo restores every file and track row.

- `engine-cli track tags update [path|identifier...]`. Flags: `--album` (string, default empty); `--artist` (string, default empty); `--artwork` (string, default empty); `--auto-install` (bool, default `false`); `--comment` (string, default empty); `--date` (string, default empty); `--dry-run` (bool, default `false`); `--genre` (string, default empty); `--json` (bool, default `false`); `--lookup` (string, default empty); `--no-cache` (bool, default `false`); `--path` (string, default empty); `--paths` (stringSlice, default `[]`); `--refresh` (bool, default `false`); `--source-url` (string, default empty); `--staging-id` (string, default empty); `--staging-ids` (stringSlice, default `[]`); `--title` (string, default empty).

  Without `--lookup replace`, no online lookup runs: only the supplied fields change, and every other embedded tag, the comment, the embedded artwork and the file name are kept. For a collection track, only the matching library fields (`--date` sets the year) follow the file; supplied `--artwork` also replaces the library artwork. `--lookup replace` identifies the file online and overwrites every untouched field, the comment and possibly the artwork with the match, and the library entry then follows the whole file. Preview with `--dry-run` first.

- `engine-cli track update <tr|id|path>`. Flags: `--album` (string, default empty); `--artist` (string, default empty); `--artwork` (string, default empty); `--clear-artwork` (bool, default `false`) (Remove the track's artwork association); `--comment` (string, default empty); `--composer` (string, default empty); `--genre` (string, default empty); `--json` (bool, default `false`); `--key` (string, default empty); `--label` (string, default empty); `--rating` (int64, default `0`); `--remixer` (string, default empty); `--title` (string, default empty); `--year` (int64, default `0`).

- `engine-cli track upgrade <id|path>`. Flags: `--auto-install` (bool, default `false`); `--candidate-url` (string, default empty); `--clear-timing` (bool, default `false`); `--confirm-fingerprint` (bool, default `false`); `--js-runtime` (string, default empty); `--json` (bool, default `false`); `--keep-timing` (bool, default `false`); `--min-bandwidth-khz` (float64, default `19`); `--no-cache` (bool, default `false`); `--query` (string, default empty); `--selection-token` (string, default empty); `--skip-metadata` (bool, default `false`); `--skip-verify` (bool, default `false`); `--sources` (string, default empty).

- `engine-cli track verify [url|path|identifier]`. Flags: `--auto-install` (bool, default `false`); `--json` (bool, default `false`); `--min-bandwidth-khz` (float64, default `19`); `--staging-id` (string, default empty); `--target` (string, default empty).
