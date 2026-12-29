---
name: engine-cli
description: Use Engine CLI to inspect, edit, analyze, import, synchronize, back up and undo changes to Engine DJ music libraries, manage custom tags and saved cues, and operate its local HTTP API.
author: alexgorbatchev
metadata:
  created_on: 2026-10-30 19:40
  last_modified: 2026-12-16 05:38
  status: current
---

Prefer `--json` where a command offers it. `AGENT=1 engine-cli <command...> --help` prints each command's full description, arguments and flags; the references below list command paths, flag types and defaults, and the contracts help leaves out. Paths always refer to the machine running the CLI or API, not a remote browser's filesystem. The command references below describe the Go release. For a Blood build (`engine-cli --version` includes `-blood`), use the [Blood command reference](https://github.com/alexgorbatchev/engine-cli/blob/port/9830-blood-engine-cli/blood/README.md) and the executable's own help.

## Select the operation

| Goal | Reference |
| --- | --- |
| Inspect, verify, refresh, repair saved Smartlists, back up, restore, sync or undo a library | [Library commands](references/library.md) |
| Browse/edit playlists, membership, import/export M3U | [Playlist commands](references/playlist.md) |
| Inspect/edit tracks, metadata, cues, grids, artwork, analysis and duplicates | [Track commands](references/track.md) |
| Manage library-local categories, values and reconciliation | [Custom tags](references/tag.md) |
| Read played sessions or create a playlist from one | [Sessions](references/session.md) |
| Import/export a DJ application's library | [Migration](references/migrate.md) |
| Acquire, inspect and import staged media | [Staging](references/staging.md), [Mixes](references/mix.md) |
| Watch local folders, queue files, prepare staged copies and review incoming imports | [Incoming local files](references/intake.md) |
| Use a local API, runtime checks, managed tools or AI providers | [HTTP API](references/api.md), [System](references/system.md), [Tools](references/tool.md), [Shared dependencies](references/tools.md), [AI](references/ai.md) |

`engine-cli help`, `engine-cli completion` and `engine-cli skill` (prints the skill install command) are the standard generated commands.

`stringSlice` flags accept comma-separated or repeated values; `stringArray` flags accept repeated values without splitting commas. Explicit `--flag=false` preserves false; an explicitly empty string can clear a value, while omission preserves it. Empty path flags select the documented default rather than a literal path. Numeric zero metadata defaults change nothing unless the flag is given: `track update --rating=0` means unrated and `--year=0` clears the year; `api serve --port=0` picks a free port.

## Root flags and environment

- `--lib-dir, -l` (string; default `~/Music/Engine Library`): the Engine library. Pass an explicit path for removable or non-default libraries.
- `--no-backup` (bool; default `false`): skip the automatic pre-mutation snapshot. Desktop protection and undo history still apply.
- `--progress-json` (bool; default `false`): newline-delimited progress events on stderr (percentage, phase, failure codes; 100 is success); results stay on stdout.
- `--help, -h` (bool; default `false`); `--version, -v` (bool; default `false`).

`AGENT=1` (`true`, `yes`) selects agent-oriented help and progress. `XDG_STATE_HOME` locates UI and preference state (`$XDG_STATE_HOME/engine-cli/state.db`, else `$HOME/.local/state/engine-cli/state.db`; `--state-db` overrides it). `XDG_DATA_HOME` locates managed tools (fallback `$HOME/.local/share/engine-cli/bin`). Audio operations need FFmpeg/FFprobe on `PATH`; outdated or missing ones are replaced by managed copies, which share one directory. `ENGINE_LIBRARY_PATHS` is a semicolon-separated library list for `api serve`, overridden by repeated `--library`. `COLUMNS` sets help width.

## Safe operating workflow

1. Select the library with `engine-cli -l "/music/Engine Library"`. Run `engine-cli system check --checks engine_desktop --json`, and `engine-cli library verify` when investigating collection health. Work through CLI operations rather than editing Engine's SQLite files, which bypasses snapshots, Desktop protection and undo.
2. Read identifiers through `playlist list`, `track inspect`, `library entity list` or the matching list command. Numeric IDs are library-local; prefer opaque `eng:<instance>:<kind>:<entity>` references where accepted. Titles and basenames are not identities.
3. For reviewed operations, run `--dry-run --json` with the complete inputs, check the impact, and keep the exact `plan_token` and revision. Apply the same inputs with `--plan-token <token>` and without `--dry-run`. A token is only valid unmodified and fresh; a refused preview, unsupported input or conflict needs a new review, not a guessed force flag. The review's `undo_coverage` (`scope`, `single_record`, `effects` of `{kind, count, unit}`) states what one Undo restores; report that rather than assuming.
4. Writes recheck that Engine DJ Desktop is closed, take a safety snapshot and record undo. Close Desktop before applying; a missing or failed Desktop observation does not permit a write (Linux reports Desktop absent). Source audio is moved or deleted only when the operation explicitly requests it.
5. Read the result before reporting success. Some batches keep successful items when later ones fail or are cancelled; report completed, failed and cancelled counts. An accepted write whose output was lost may still have happened, so check job status and undo history instead of replaying it.
6. Inspect `engine-cli library history` and preview `engine-cli library undo <id> --dry-run` before applying. Undo preserves unrelated later edits and refuses conflicts; `--force` is explicit consent to a destructive conflict resolution, not a retry. Keep backups and pending recovery data; deleting them only hides the failure.

```sh
engine-cli -l "/music/Engine Library" track batch capitalize 12 34 --fields title,artist --recipe title --dry-run --json
engine-cli -l "/music/Engine Library" track batch capitalize 12 34 --fields title,artist --recipe title --plan-token "<token-from-preview>" --json
engine-cli -l "/music/Engine Library" library undo "<history-id>" --dry-run
```

Custom tags: list the taxonomy, inspect assignments and keep the global revision. Single-track `--values` replaces the whole value set and `--values=` clears it; batch add/remove keeps untouched values and needs the reviewed token. Category/value deletion and orphan reconciliation have their own previews; an assignment edit is not deletion consent.

Hot cues: inspect first, then pass the inspected revision, slot A–H and fractional seconds. Other slots and native performance data are preserved. `saved_performance_storage_unavailable` means the library has no native performance table, so use a library that has one; `saved_performance_unavailable` is a failed read (check access and refresh); `invalid_saved_performance` means saved cues or loops could not be decoded safely (check the track in Engine DJ).

## HTTP API

Start a loopback server with `engine-cli -l "/music/Engine Library" api serve --port 8787`, adding only exact trusted browser origins with `--allow-origin`; keep origin protection on and the bind on loopback. `GET /v1/operations` returns the live operation schema; envelopes are in the [HTTP API contract](https://github.com/alexgorbatchev/engine-cli/blob/main/docs/http-api.md). Keep the same library endpoint through review, apply and observation. For a hosted UI paired with a local library, use `engine-cli api companion` (see [API commands](references/api.md)).

`POST /v1/operations/{name}` returns a job receipt; poll `GET /v1/jobs/{id}` to a terminal state, or replay progress from SSE `/v1/jobs/{id}/events`. `POST /v1/jobs/{id}/cancel` requests cancellation without rolling back completed work. Jobs live only as long as the server process; undo history persists. After a disconnect or failed status read, check status and history rather than resubmitting.

## Errors and recovery

The CLI exits 0 on success and nonzero on argument, validation, protection, I/O and operation failures. API errors carry `code`, CLI progress and results `error_code`; `operation_failed` is the unclassified fallback. Stale revision or plan errors need reinspection and fresh consent; pending history recovery needs `library history` inspection and an explicit recovery. Missing managed tools need `tool upgrade <tool>` or the operation's `--auto-install`, both network installs the caller has to intend.

Damaged saved Smartlist links: `library smartlist-repair preview --json`, review the reconnect and removal actions, apply with the exact `--plan-token`. Protected edits repair links first under their own snapshot and Undo ID, separate from the requested edit's, so check the repair outcome even when the edit fails. `smartlist_repair_pending` means an interrupted repair: close Desktop and run `library smartlist-repair recover`, and keep the repair storage if validation refuses recovery.

## Contributing fixes

When you verify a bug in this tool or a mismatch between this skill and the tool, fix it in
<https://github.com/alexgorbatchev/engine-cli> with a regression test that fails without the fix, and open a
pull request. Use a minimal sanitized reproduction; keep raw logs, transcripts, credentials, private
endpoints and caller data out of the pull request.
