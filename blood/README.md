# Engine CLI in Blood

This review build targets Engine CLI at `9d69a8c7b8fd928a9fe7d81dcdae4d462e1ac0de`, the revision Engine UI uses. The HTTP API was compared with that revision. The commands were ported earlier and compared with v2.12.2 at `31c6d99d854b71c5579e3e08445eea9aceb98c74`, so they may lack behavior added since. The build runs native Blood code with SQLite and the pinned Engine Library, DJTools and CLI Command Kit packages. Support is limited to the commands in this document. Use a copy of an Engine library when evaluating the review build.

## Build

Use Blood 0.0.26 and SQLite 3.55.0. Put the compatible `sqlite3` executable first on `PATH` for the native tests. Set `ENGINE_CLI_SQLITE` to an absolute path to select the executable used by the CLI. The macOS system `sqlite3` 3.51.0 lacks an option required by the pinned Engine Library.

```sh
cd blood
just setup
just check
just test
just build
./engine-cli --help
```

## Commands

| Command | Supported behavior and differences from v2.12.2 |
| --- | --- |
| `tool inspect TOOL` | Reports the detected version, required version and native JSON availability for a managed tool. |
| `tool dependencies inspect TOOL` | Reports the tool's dependency checks in its own managed executable context. |
| `tools inspect` | Reports all four tools and their shared requirements, retaining each tool's observed copy and version. |
| `playlist list` | Lists the saved hierarchy in sibling order. Agent mode gives an indented plain-text list. |
| `playlist inspect ID...` | Reads up to 500 positive numeric IDs in request order. JSON preserves unresolved membership entries and saved member order. |
| `playlist create NAME [--parent ID\|REF] [--folder]` | Creates a playlist at the root or appends it under an existing parent. Engine stores folders and playlists in the same native table. |
| `playlist move ID\|REF --to ID\|REF\|0 [--before ID\|REF]` | Moves a playlist or folder, including its descendants, and keeps memberships. Use zero for the root. Without an insertion sibling, the operation appends within the destination. Updates native Smartlist paths and links. |
| `playlist rm ID\|REF [--force] [--dry-run]` | Deletes the selected playlist or folder and its memberships. Use `--force` (or `-f`) when it contains child playlists or saved Smartlists. The preview reports how many playlists, Smartlists and memberships would be deleted. |
| `playlist reorder ID\|REF --rows ROWS --drop GAP` | Preview with `--dry-run` and repeat the same move with `--plan-token` to apply. Rows and gaps are zero-based. Repeat `--rows` and `--view` or pass comma-separated lists. A supplied `--view` lists local track IDs in saved order (or reverse order with `--descending`). Filtered views retain hidden and unresolved native memberships. The preview token is specific to this build and the selected library. |
| `playlist export ID\|REF --path PATH` | Reviews and creates an M3U or M3U8 using saved direct membership order and native track origins. Use `--dry-run` first, then repeat the options with `--plan-token`. |
| `playlist import PATH --name NAME` | Reviews local M3U/M3U8 entries against existing tracks. Repeat the options with `--plan-token` to create the playlist. Unresolved entries require a review with `--skip-missing`. Apply returns an undo ID. |
| `playlist track add ID\|REF TRACK...` | Append tracks in request order. Existing members stay where they are. |
| `playlist track rm ID\|REF TRACK...` | Remove direct memberships and retain the tracks in the collection. |
| `playlist track move SOURCE DESTINATION TRACK...` | Remove from the source and append to the destination. If the destination already contains a track, keep its existing position. |
| `playlist rename ID NAME` | Renames a playlist or folder and keeps its links. Refuses any collection with saved Smartlists because their stored paths may need to change. |
| `session list` | Lists played sessions newest first. With `--json`, `available:false` indicates missing history or missing native history tables. |
| `session inspect ID` | Reads every play in order, including repeats and plays with no corresponding collection track. Use `--json` for raw Unix timestamps and track IDs. |
| `session import ID` | Reviews a new playlist from played tracks. Repeat the preview options with `--plan-token` to apply. |
| `staging list` | Lists staged tracks and mixes in creation order, oldest first. Supports `--json`. |
| `staging inspect ID` | Reads a staged track or mix, including the ordered children of a mix. Supports `--json`. |
| `staging rm ID...` | Removes the selected staged tracks and mixes. Removing a mix also removes its staged children. A queue-owned item blocks the whole request. Use `library history` to find the undo receipt. |
| `staging retry ID` | Retries a failed staged track, or the failed tracks of a staged mix, through the installed companion. Supports `--json`. |
| `staging import ID...` | Installs ready staged audio under the library's `Music/staging` folder and adds it to the collection. Use `--to-playlist ID\|REF` to append the imported tracks to an existing playlist and `--json` for structured results. |
| `mix inspect QUERY` | Previews a mix and its tracklist through an installed Blood `fetch-mix` build. Accepts a search query or URL and supports `--json`. The preview neither downloads tracks nor stages them in the Engine library. |
| `mix candidates QUERY` | Returns a candidate list through an installed Blood `fetch-mix` build and saves a selection token. |
| `mix fetch QUERY` | Downloads a tracklist through Blood `fetch-mix`. Staging retains the ordered tracks, including failed downloads. A mix with usable audio returns an operation ID even if some tracks failed. |
| `track inspect ID...` | Reads up to 500 positive numeric IDs in request order. Inline art can be returned. Artwork-cache lookup and play history are unavailable. |
| `track duplicate list` | Lists possible duplicates by artist and title, filename and duration, or both. Select a rule with `--type metadata` or `--type filename-len`. Overlapping matches share one group. Use `--json` for structured results. |
| `track duplicate inspect ID\|REF...` | Compares track format, bitrate, duration, file size, saved cues, loops, play status and direct playlist memberships in request order. Stable references require a registered collection. |
| `track analyze ID\|REF\|PATH...` | Analyzes BPM, musical key, and beat grids with Blood using FFmpeg and FFprobe on PATH. Accepts `--bpm`, `--key`, `--grid`, `--bpm-range`, `--missing-only`, and `--json`. Analyzes up to four tracks concurrently and reports results in request order. Completed writes survive cancellation and share an undo ID. |
| `track tags inspect SELECTOR...` | Reads embedded media metadata through managed `tag-track`. Accepts local files, collection IDs and stable references, or `--staging-id`. Batch options retain order and report individual failures. |
| `track candidates QUERY` | Returns a candidate list through an installed Blood `fetch-track` build and saves a selection token. |
| `track fetch QUERY` | Downloads a track into staging through an installed Blood `fetch-track` build. Returns the staged item and companion result. |
| `track verify SELECTOR` | Reports spectral bandwidth, peak, RMS, and suggested gain through an installed Blood `fetch-track` build. Accepts a path, URL, collection ID or stable reference, or `--staging-id`. Use `--min-bandwidth-khz` to set the cutoff. `--auto-install` allows the installed companion to provision its own dependencies. |
| `track update ID` | Edits collection fields only. Accepts `--title`, `--artist`, `--album`, `--genre`, `--comment`, `--label`, `--composer`, `--remixer`, `--year`, `--rating` and `--key`. An explicit empty string clears a text field other than title. The rating is 0–5. Key accepts a note name or Camelot key. |
| `track batch update ID\|REF\|PATH...` | Reviews the exact collection metadata changes and applies them together. Supports the scalar fields from `track update`. |
| `track batch find-replace ID\|REF\|PATH...` | Reviews literal or regular-expression replacements in selected text fields. Add `--match-case` for case-sensitive matching. |
| `track batch capitalize ID\|REF\|PATH...` | Reviews neutral ASCII upper or lower casing and Turkish dotted and dotless I. |
| `track color list` | Lists color assignments in local track order and counts assignments whose origin is absent. |
| `track color inspect ID\|REF\|PATH` | Reads one track color and the shared track-color revision. |
| `track color update ID\|REF\|PATH --color '#RRGGBB' --revision HASH` | Sets a saved color. Use `--color=` to clear it. Get the revision from `track color inspect`. |
| `track color reconcile --revision HASH` | Reviews colors for unavailable tracks with `--dry-run`. To remove the reviewed colors, repeat with `--plan-token` in place of `--dry-run`. Get the revision from `track color list`. |
| `tag category list` | Reads the custom-tag taxonomy, per-value counts, and revision. |
| `tag category create NAME --revision HASH` | Creates a category using the current revision from `tag category list`. |
| `tag value create NAME --category ID --revision HASH` | Adds a named value to a category. |
| `tag category update ID --name NAME --revision HASH`, `tag value update ID --name NAME --revision HASH` | Renames an existing category or value. Tag writes preserve assignments, take a backup by default, and print an undo ID when they change stored data. |
| `tag category delete ID --revision HASH`, `tag value delete ID --revision HASH` | Run with `--dry-run` to review affected tracks and assignments, then repeat with `--plan-token TOKEN` in place of `--dry-run` to apply. Changes take a backup by default and return an undo ID. |
| `tag reconcile --revision HASH` | Reviews custom-tag assignments for unavailable tracks with `--dry-run`. Apply the reviewed changes with `--plan-token TOKEN`. If nothing needs removal, no new backup or undo ID is created. |
| `track custom-tags list` | Reads the same taxonomy and revision with saved assignments in local track order. |
| `track custom-tags inspect ID\|REF\|PATH` | Reads a track's assigned values and the current taxonomy revision. |
| `track custom-tags batch-inspect --tracks SELECTORS` | Reads per-value counts across up to 500 track selectors. Repeat `--tracks` or separate selectors with commas. Quote CSV fields containing commas. |
| `track custom-tags update ID\|REF\|PATH --values VALUES --revision HASH` | Replaces all values on one track using the revision from inspection. Use `--values=` to clear them. |
| `track custom-tags batch-update --tracks SELECTORS --add VALUES --remove VALUES --revision HASH` | Add `--dry-run` to review the counts and plan token. Repeat with `--plan-token` in place of `--dry-run` to apply. Use explicit empty lists for any action you want to omit. Both assignment commands take a backup by default and report an undo ID when they change assignments. |
| `track cue inspect ID\|REF\|PATH` | Reads native hot cues and loops through DJTools. Returns the Go-compatible revision when stored beat data exists. |
| `track cue set ID\|REF\|PATH --slot A --position SECONDS --color '#RRGGBB' --revision HASH` | Sets one hot cue at an exact source position. Add `--name TEXT` to set its name. Preview the same edit with `--dry-run`. |
| `track cue clear ID\|REF\|PATH --slot A --revision HASH` | Clears one slot. Preview the same edit with `--dry-run`. |
| `track grid update ID\|REF\|PATH` | Edits native saved beat timing and updates the track BPM. Use `--dry-run --json` to preview the edited grid. |
| `library verify` | Read-only checks for missing files, size mismatches, missing album art records, unresolved origins and empty playlists. |
| `library discover [PATH...]` | Finds libraries at the supplied roots and their `Engine Library` and `Music/Engine Library` paths. With no roots, checks Music and the attached local drives on macOS and Windows. Elsewhere, pass paths to check attached drives. Reads database headers and registration metadata. Remembers found paths in the local state database, selectable with `--state-db`. Supports `--json`. |
| `library preferences list` | Lists known paths, sidebar names, visibility, retirement, and registration status. Supports `--json` and `--state-db`. |
| `library preferences update <path>` | Changes the local sidebar name or visibility. Use `--name NAME`, `--hidden`, or `--hidden=false`. Supports `--json` and `--state-db`. |
| `library register [--new-copy]` | Register the collection for stable references. On a copied collection, use `--new-copy` to assign a distinct instance ID and retain playlist lineage. Changes are backed up by default and can be undone. |
| `library entity list` | List stable track and playlist references from a registered collection. Supports `--json` and does not change the collection. |
| `library backup [PATH]` | Save the standard Engine databases and flat artwork cache. Choose a parent directory with the optional path or `-o, --out-dir PATH`. Lists available snapshots with `--list` without writing. |
| `library restore SNAPSHOT` | Supply an existing collection with `--lib-dir PATH`. Replaces the standard files present in the snapshot. Use `--dry-run` to read and validate the proposed destinations and `--json` for structured results. |
| `library history` | Lists durable Blood single-track metadata, batch metadata, color, custom-tag, cue, grid, playlist and registration receipts. Restore receipts are stored separately. Also lists portable staging removals and file undo receipts from the Go and Blood CLIs. |
| `library undo [HISTORY-ID]` | Reverts a supported edit when its original library and affected values match. Use `--dry-run --json` to review it. Supply an explicit ID for collection edits, or omit it to undo the latest staging removal. Use `--force` to recover an interrupted staging operation or replace changed staging files after review. |
| `api serve` | Starts the [HTTP API](#http-api) on 127.0.0.1. |
| `ai list`, `ai inspect PROVIDER` | Reads provider information from fetch-mix 2.1.4 or newer. Use `--json` for compact output. Requires no selected Engine library. |
| `system check` | Desktop status requires no library. macOS uses the OS process table. Linux reports Desktop absent. Unavailable status fails closed. |
| `help`, `--help`, `--version`, `completion`, `skill` | Native command-tree help and version. Completion supports Bash, Zsh, Fish and PowerShell. The skill links to this reference for the Blood build. |

Except where shown above, native command spelling and help may differ. Use `--json` for structured results on the inspect, edit, verify, history, undo and system-check commands. Structured reorder previews report `playlist_id`, `track_ids`, `can_apply` and `plan_token`. Applied membership edits return the affected playlist and track IDs plus an `undo_id`. An unchanged add or same-playlist move creates no receipt. Membership batches commit together and accept up to 500 local track IDs, exact stored paths or registered references. Create, move, removal, reorder and membership commands accept stable playlist references. Create and move return the playlist ID, title, parent ID and undo ID in JSON. An unchanged move returns an empty undo ID and creates no backup or receipt. Playlist reads and checked reorder resolve native origins first, then use the local track ID for memberships with the collection UUID. Individual add, remove and move still require a unique native origin for each selected track. `--lib-dir PATH` or `-l PATH` chooses the library and defaults to `~/Music/Engine Library`. `AGENT=1` selects compact agent output. Managed inspection commands emit progress events. Other commands use numeric selectors in the chosen library. Go's `--progress-json` and global state flags are unavailable.

Custom-tag inspection opens the released CLI’s companion store read-only and leaves an absent store uncreated. Counts in the taxonomy reflect available track origins, and batch counts reflect distinct selected local tracks. All four commands support `--json` and report the same revision for a given store.

Track colors live in the library's companion SQLite database. Ordinary reads and edits retain assignments for unavailable origins. Apply and undo require Desktop to be closed. Changed edits return an undo ID and take a safety snapshot by default, including the existing color database when present. Use `library undo` with that ID to restore the previous assignments if the color state still matches the edit.

## Staged track and mix downloads

Run `track fetch QUERY --json` to download into the library's staging area. For a reviewed choice, run `track candidates QUERY --json` first, then repeat the query and search options with `--selection-token TOKEN --candidate-url URL`. The URL must appear in the saved candidate set. Fetch uses local FFprobe and extracts any attached image with FFmpeg.

Successful downloads report an operation ID for `library undo ID`. Failed or cancelled downloads remain visible in `staging list` without a completed undo receipt. Use `staging inspect ID` to see the error. This build accepts staging downloads only and refuses `--import` before downloading.

Run `mix fetch QUERY --json` to stage the mix and its tracks. `mix candidates` provides a selection token for the same `--selection-token` and `--candidate-url` workflow. A mix returns success when at least one track stages successfully. Check the mix and each track's status to see which downloads failed. The undo receipt covers the mix's working files and staged tracks. A mix with no usable tracks returns an error and retains staging for inspection.

Close Desktop, then run `staging import ID... --to-playlist ID --json` to add staged audio to the collection. Passing a mix imports each ready track once. Failed tracks stay staged and appear under `failed` with an error code. The command prints one operation ID covering the whole import. `library undo ID` removes the imported tracks and installed audio, restores the staged files, and keeps later unrelated edits. Undo refuses if the installed audio has changed. The Go and Blood CLIs can undo each other's completed imports.

An interrupted import, or an interrupted undo of one, leaves a pending receipt that blocks further edits from the Blood CLI. Blood refuses to recover it, including with `--force`. Run `library undo ID --force` with a Go build that supports `staging import`.

## Embedded track tags

Use `--path` to select a file whose name looks like a track ID. Repeat `--paths` or `--staging-ids`, or give them comma-separated values with CSV quoting for paths that contain commas. Library-backed selectors read the saved collection without writing to it. Staged media must be regular files within staging. A batch returns successful inspections and individual errors in request order, and exits with failure if any inspection failed. Use `--json` for compact output.

## Played sessions

Sessions read `Database2/hm.db` and inspect resolves saved track copies against `Database2/m.db` by exact path, then exact origin ID and database UUID. The history reader does not create or modify either database. SQLite may use sidecars to read committed WAL data. Displayed times and generated titles use the host's installed IANA time zone data. An empty or unknown zone uses local time. Inspect does not display a play time when the recorded zone is NULL.

Import keeps the first play of each resolved track in play order. Review with `--dry-run` and, if needed, `--skip-missing` to omit missing tracks. The destination defaults to the collection root and the playlist name defaults to the session title with a numeric suffix when the title is taken. Apply takes a safety snapshot by default and returns an undo ID. It writes only to the main collection database and uses the same destination and recovery safeguards as playlist file import.

## Playlist files

Import accepts UTF-8, Windows-1252 and ISO-8859-1, local paths and local file URIs.
It preserves first-occurrence order and uses the exact stored track identity. It requires
an unambiguous destination sibling chain and persisted ancestors, and refuses collections
with saved Smartlists. An import review also binds the observed playlist structure.
The native write rechecks reviewed destination rows and exact stored track rows under the
SQLite lock. Media presence and normalized path aliases are checked immediately before the
write, outside that lock. Close Desktop before apply or undo.

Import writes a durable start receipt before changing the database and a second receipt
with committed native row IDs for undo. If apply fails after writing the start receipt,
Blood fences collection writes until the outcome is inspected. The message names the
start receipt, which records the reviewed IDs, preimage and default safety snapshot.
An interrupted import can require manual recovery. Undo checks the recorded playlist
structure and native membership links before deleting the new playlist and restoring
its predecessor link. Review tokens and undo receipts are specific to this implementation.

Export accepts a numeric playlist ID or a stable reference. Review reports unresolved and unavailable media. To omit those entries, include `--skip-unavailable` in both review and apply. Supply `--path-mode relative` for paths relative to the destination directory. M3U and M3U8 use UTF-8 by default. M3U also accepts `--encoding windows-1252` and `--encoding iso-8859-1`.

Apply checks the Blood preview token against the current source and destination. The destination directory must exist and the destination file must be new. A new file may be visible during the write. Export reads the collection and creates only the requested file.

## HTTP API

`api serve` prints its address and runs until SIGINT or SIGTERM. Stopping it cancels queued jobs and reads, waits for started writes to finish and exits with status 0. Job status is kept in memory only.

| Option | Behavior |
| --- | --- |
| `--port PORT` | Listens on 127.0.0.1 at this port. The default is 8787, and 0 selects a free port. |
| `--allow-origin ORIGIN` | Permits a browser origin. Repeat it or separate origins with commas. |
| `--library PATH` | Opens another library at startup. Repeat it for several. `ENGINE_LIBRARY_PATHS` holds a semicolon-separated default. |
| `--state-db PATH` | Selects the database that keeps library preferences and write request IDs. |

The global `--lib-dir` and `--no-backup` options apply to the server's default library and writes. Every request needs a loopback `Host`, and a browser request needs an allowed `Origin`. Request bodies are limited to 1 MiB.

| Route | Purpose |
| --- | --- |
| `GET /v1/operations` | Lists the supported operations and their parameters. |
| `POST /v1/operations/{operation}` | Submits a job and answers 202 with its status and `Location`. |
| `GET /v1/jobs/{id}`, `POST /v1/jobs/{id}/cancel` | Reads or cancels a job. |
| `GET /v1/jobs/{id}/events` | Streams progress as server-sent events and resumes from `Last-Event-ID`. |
| `GET /v1/jobs/active-writes` | Lists unfinished collection writes without job IDs. |
| `GET /v1/requests`, `POST /v1/requests/{id}/operations/{operation}`, `POST /v1/requests/{id}/close` | Submits a write at most once and finds its outcome after a lost response. |
| `GET /v1/libraries`, `POST /v1/libraries` | Lists or opens libraries. Each open library repeats the routes in this table under `/v1/libraries/{key}`. |
| `GET /v1/library-preferences`, `PATCH /v1/library-preferences` | Reads or changes sidebar names and visibility. |
| `GET /v1/system/check` | Reports whether Engine DJ Desktop is running. |
| `GET /v1/tracks?ids=\|refs=`, `GET /v1/playlists?ids=\|refs=` | Reads up to 500 tracks or playlists in request order. |
| `GET /v1/tracks/{id}` | Reads one track by numeric ID or registered reference. |
| `GET /v1/tracks/{id}/performance`, `GET /v1/tracks/{id}/beatgrid` | Reads saved cues and loops, or the saved beat grid and its lock. |
| `GET /v1/tracks/revision` | Changes with every commit to the collection. |
| `GET /v1/sessions?q=&track=`, `GET /v1/sessions/{id}` | Searches played sessions or reads one with its tracks. |
| `GET /v1/staging` | Lists staged items outside the incoming queue. |

Operations take the parameter names that the target revision documents. Review operations take `dry_run` and return a `plan_token`, which applies exactly that review.

| Area | Operations |
| --- | --- |
| Library | `library.discover`, `library.entity.list`, `library.preferences.list`, `library.preferences.update`, `library.register`, `library.undo`, `system.check` |
| Playlists | `playlist.list`, `playlist.tree`, `playlist.inspect`, `playlist.create`, `playlist.rename`, `playlist.move`, `playlist.rm`, `playlist.reorder`, `playlist.import`, `playlist.export`, `playlist.track.add`, `playlist.track.rm`, `playlist.track.move` |
| Tracks | `track.list`, `track.inspect`, `track.update`, `track.batch.update`, `track.batch.find-replace`, `track.duplicate.list` |
| Cues, grids and colors | `track.grid.update`, `track.cue.inspect`, `track.cue.set`, `track.cue.clear`, `track.color.list`, `track.color.inspect`, `track.color.update`, `track.color.reconcile` |
| Sessions and staging | `session.list`, `session.inspect`, `session.import`, `staging.list`, `staging.inspect`, `staging.import`, `staging.rm` |

`track.update` accepts the `revision` of an earlier read as `expected_revision`, and `track.batch.update` accepts `expected_revisions`, a map from track ID to revision. Each revision is compared before the edit and again inside the transaction that saves it. When a track has changed or is missing, the edit saves nothing and fails with `track_changed_since_view`.

Collection writes run one at a time across all open libraries, in the order they arrive. Reads that arrive after a waiting write run after it.

Differences from the target revision:

- The catalog lists only operations that work in this build. Others answer 404 as unknown operations. Routes for audio, PCM, waveforms, artwork, intake, upgrades, browsing and companion access also answer 404.
- `GET /v1/requests` omits `track_upload` because track uploads are unavailable.
- Some commands have no operation yet. Custom tags are missing because the target revision saves them in a newer format than this build reads. `track.batch.capitalize` is missing because this build cannot change the case of accented text or use title case. `library.backup`, `library.restore`, `library.history`, `library.verify`, `track.duplicate.inspect` and the acquisition, analysis and tag inspection commands are not offered yet.
- These parameters are refused as unknown fields: `tracks` for `playlist.create`; `identifiers` and `exclude` for `playlist.rm`; `unique_name` for `playlist.import`; `identifiers`, `source`, `tracks`, `folder`, `name` and `resume_names` for `playlist.export`; `artwork_path` and `clear_artwork` for `track.update`; `tracks`, `exclude`, `artwork_image`, `clear_artwork` and `report_id` for `track.batch.update`; `exclude` for `track.batch.find-replace`; `plays` for `session.import`; `analyze` and `bpm_range` for `staging.import`; and every parameter except `id` for `library.undo`.
- `library.undo` reverts Blood edits, staging removals and completed staging imports. It cannot revert other edits recorded by the Go server, and the Go server cannot revert Blood collection edits. Its result has only `id`, `operation`, `state` and `undo_of`, and its job has no `history_id`.
- `group_id` and `history_source` are accepted but not recorded.
- Membership edits apply to all requested tracks or none. The target revision keeps the tracks that succeed.
- Reviewing a batch edit fails when a track is missing. The target revision lists it as `unresolved`.
- Playlist edits do not remove broken Smartlists, so they never return `smartlist_repair`. `playlist.tree` lists Smartlists without `trackCount`.
- The tracks of a playlist kept by tags are read-only, as at the target revision. This build also refuses to delete such a playlist, and rating edits do not update it.
- Cancelling stops a queued job or a read. A write that has started finishes, and its job reports what it saved.
- A failed job has no `result`.
- Jobs report `queued`, `phase_start` and their final event. They send no intermediate phases or percentages.
- At most 16 jobs run at the same time. Others wait in the queue.
- Messages for malformed JSON, wrong parameter types and file system errors use different words with the same error codes. Parameter names are case-sensitive.
- `quality` in track records is always null because this build has no quality cache.
- Saved performance has no `revision` for a track without saved beat data, so its cues cannot be edited.
- Staged items have no `matches`. They show `duration`, `bitrate`, `genre` and `year` only when their manifest holds them, because the server does not probe staged audio.
- `/v1/libraries/{key}` without a further path answers 404 without a redirect.
- A malformed `Host` header, oversized headers and a chunked body over 2 MiB are refused before the API adds its own headers and error body.

## Write safety

Close Engine DJ Desktop before applying a write. The CLI checks again before snapshotting and committing. An unknown status blocks writes. Apply obtains a per-library Blood edit lock and uses SQLite to compare the database identity, entity identity and recorded values in the write transaction. Desktop and other tools do not share this advisory lock. While evaluating the build, keep other writers closed.

Each edit creates a safety snapshot under `.engine-cli/backups/blood-<ID>/`. The snapshot uses SQLite online backups for `Database2/*.db` and root-level `*.db` files. It publishes after all database copies pass checks. The databases are copied individually and artwork is outside the snapshot. `--no-backup` skips the copies and retains Desktop protection and receipts. The CLI writes a durable receipt before committing; history compares it against the database to report the resulting state. An interrupted undo can have an `undo_pending` or `conflict` status and requires inspection before further edits. Edit history and automatic edit snapshots remain Blood-specific formats. Create and move undo require the recorded playlist hierarchy, Smartlist revision and target membership rows to match. Playlist removal leaves tracks and audio in place. Its undo restores deleted playlist rows, ordered memberships and healthy Smartlist links and rules. Inspect `library undo HISTORY-ID --dry-run --json` after an interrupted removal undo and retry if it reports `can_undo: true`. A changed hierarchy, saved Smartlist, or affected membership prevents undo. Removal refuses stale references, ambiguous paths and membership links between playlists in the affected hierarchy before writing. It also refuses stale Smartlist links and pending Go repair journals before writing. Use the released CLI to preview Smartlist repair, recover a pending repair, or undo Go reconnect-only repairs and amended deletions. Forced undo and automatic reconciliation with other writers are unavailable.

## Track colors

Both color commands read the Go CLI's library-local color database. They resolve colors by stored origin, show the same revision as Go, and leave the database and unavailable assignments intact. If the color database is absent, they report an empty list or an unassigned track.

## Saved hot cues

Inspect a track by positive local ID, a unique stable reference, or its exact stored path. Supply the inspected `--revision` to confirm the saved state for either edit. Slots are case-insensitive A–H. Set accepts finite nonnegative seconds through the track's stored extent, a `#RRGGBB` color and an optional name of at most 255 UTF-8 bytes. Both edits accept `--dry-run` for read-only validation and return the predicted revision. A changed apply reports an undo ID. Repeating an edit that leaves the decoded cue payload identical creates no snapshot or receipt.

Cue edits require an existing readable performance row and beat blob. Use the released CLI for tracks whose timing must be initialized from the track header or source media. The transaction updates only `quickCues`. Engine's standard trigger updates the track edit timestamp. The main cue, other slots, loops, beat data and other performance columns are preserved. The Go and Blood compressors can produce different bytes for the same markers. The revision reported by either CLI describes the bytes saved in the selected collection. Cue undo requires the applied revision and restores the original cue bytes, including whether an absent cue blob was NULL or empty. An interrupted undo can be retried while that revision is still current.

## Batch track metadata

Select 1–500 positive local IDs, stable references from a registered library, or exact stored paths. Duplicate selectors resolve to one row in first-seen order. A missing or ambiguous selector, missing native origin, unsupported SQLite value, or unsupported timestamp trigger blocks the batch. Use `--dry-run --json` and then repeat the selection and edit options with the returned `--plan-token`. Blood tokens are specific to this build and library. The released Go `track batch update` applies directly.

`update` accepts title, artist, album, genre, comment, label, composer, remixer, year, rating and key. A title must contain non-whitespace text. Text is stored exactly as supplied, including empty strings in other text fields. Year is 0–9999, rating is 0–5 stars and `--key none` stores NULL. Select up to eight text fields for a transform with repeated or comma-separated `--fields`. Individual names can be CSV-quoted, as in `--fields '"title","artist"'`. Use `--find TEXT --replacement TEXT` for literal replacement or an explicit empty replacement to delete matches. With `--mode regex`, find and replacement use Blood's native regex syntax, including numbered and named captures. For example, `--find '^(.+) \(Live\)$' --replacement '$1'` removes a trailing ` (Live)`. Capitalization takes `--recipe upper|lower` and optional `--language tr`. A transform preserves stored NULLs and a review that would empty a title cannot be applied. Title casing, full Unicode capitalization and other language tags are outside this build. Reviews enforce 64 KiB per value, 4 MiB for collected metadata and 4 MiB for proposed output.

A changed apply requires Desktop to be closed. It rechecks selection and exact preimages under the SQLite writer lock and commits the changed collection fields and native edit timestamps together. Artwork, audio, performance data and other rows stay in place. The default safety snapshot uses the existing Blood edit backup. `--no-backup` retains the checked undo receipt and Desktop protection. An unchanged update creates no snapshot, write lock or receipt. A failed attempt after snapshot creation may leave its preimage snapshot for inspection.

Use `library undo ID --dry-run --json` to check the recorded postimage and `library undo ID` to restore original metadata and timestamps together. An incomplete apply or undo fences later Blood writes. The preview reports which exact image is visible and leaves the fence in place because an interrupted SQLite process can still be running. Keep all collection writers closed and inspect the receipt and any safety snapshot on an isolated copy. A confirmed transaction rollback can be retried after reviewing the error. Automatic recovery for an unconfirmed transaction outcome is outside this build.

## Saved beat grids

Select one edit per command. Times use the source timeline in seconds and markers are zero-based.

| Edit | Options |
| --- | --- |
| Shift every anchor | `--shift SECONDS` |
| Move every downbeat by one to three beats | `--bar-shift BEATS` |
| Set the downbeat nearest a source position | `--downbeat SECONDS` |
| Double or halve the tempo | `--double` or `--half` |
| Change one segment's tempo | `--tempo BPM [--marker INDEX]` (starts with segment 0 by default) |
| Insert a tempo marker on the nearest beat | `--marker-add SECONDS` |
| Move an interior tempo marker | `--marker-move SECONDS --marker INDEX` |
| Remove an interior tempo marker | `--marker-remove INDEX` |
| Fit tempo and phase from increasing tap times | `--tap TIME,TIME,TIME,TIME` (repeat `--tap` to append taps) |
| Restore the default grid | `--reset` |

The command requires an existing editable grid. It uses the native sample rate and extent, leaves source audio and other performance data alone, preserves a valid default grid, and records rounded and precise BPM in the track. Engine's standard triggers update the track's edit timestamp. A preview returns the sample rate, computed BPM and anchors, including for a locked track. Apply requires an unlocked grid and Desktop to be closed.

A changed apply creates a safety snapshot by default and returns a Blood undo ID. An unchanged edit skips the write. Undo checks the applied beat data, BPM and performance state before restoring the saved beat blob and both original BPM values. Blood and Go can compress the same grid to different bytes.

## Library backup and restore

The default parent for `library backup` is `<lib-dir>/.engine-cli/backups`. It creates a `backup_*` snapshot containing `Database2`, `Root` and `Artwork` sections as applicable. SQLite online backup includes committed WAL data. Each database is captured independently. Only the standard Engine files and the flat artwork cache are covered. Keep the released CLI and other collection writers closed during backup and restore. They use different locks.

`library restore` requires a distinct snapshot and an explicit existing target with `Database2/m.db`. It overwrites files recorded in the snapshot and keeps other target files. Go v2.12.2 snapshots are accepted only when the Go companion section is absent or its supported manifest explicitly records all companion stores absent. Blood refuses backup and restore against live Go companion databases and refuses unsupported snapshot layouts, symbolic-link destinations and aliased restore files. Use the released Go CLI for migration imports, intake and watched-folder state, and cross-process restore undo.

Dry-run reads and checks the proposed inputs and destinations without taking the write lock, writing a receipt, creating a safety backup or replacing collection files. SQLite may use WAL sidecars when opening a database read-only. Apply revalidates under the same per-library lock as other Blood writes and requires Desktop to be closed. The result reports standard files restored. An operation ID identifies the restore receipt and does not enable automatic undo. The default pre-restore safety snapshot includes standard files and artwork. `--no-backup` skips that snapshot and retains the restore receipt and the standalone library's staging behavior.

Blood records the restore plan before replacement and a separate result afterward in `<lib-dir>/.engine-cli/blood-history`. After an interruption, inspect the `.restore-start` and `.restore-result` files, the safety snapshot and any private `.engine-library-*` directory identified by the result. The result names the completed, failed or uncertain, and pending destinations. An interrupted restore blocks further Blood writes. If the process was killed, a start receipt without a result indicates unknown progress. Restore is file-by-file and cannot guarantee all-or-nothing recovery from a crash or power loss. Preserve the staging evidence and inspect the destination files before repairing or retrying on an isolated copy.

Runtime checks exercised the actual released Go executable and the Blood build on synthetic SQLite data. Guarded native tests cover playlist order and origin resolution, stale reviews, Desktop refusal, atomic membership writes, snapshot copies, conflict-checked undo, restore receipts and DJTools-backed cue reads. Compiled macOS fixtures also exercised committed WAL, both standard Go/Blood snapshot directions, Go restore undo and an interrupted Blood restore with retained preimages. The native Blood 0.0.26 runner provides no statement coverage report. The released Go baseline host collector reported 39.27% aggregate coverage against the existing 90% gate. That result does not certify this preview. Opening modified libraries in Engine DJ Desktop remains unverified.

## Released commands still missing

The following are v2.12.2 command paths outside the Blood command tree. They require additional standalone library operations or application workflows.

| Area | Command paths relative to the area |
| --- | --- |
| `api` | `companion` commands and the browsing options of `serve` |
| `intake` | `cancel`, `enqueue`, `import`, `import-review`, `list`, `pause`, `process`, `resume`, `retry`, `watch activate`, `watch add`, `watch disable`, `watch enable`, `watch list`, `watch reconcile`, `watch remove` |
| `library` | `create`, `delete`, `fixture capture`, `media aggregate`, `move`, `prune`, `refresh`, `smartlist-repair apply`, `smartlist-repair preview`, `smartlist-repair recover`, `sync` |
| `migrate` | `export`, `import` |
| `tool` | `dependencies install`, `dependencies update`, `upgrade` |
| `tools` | `dependencies install`, `dependencies update` |
| `track` | `add`, `artwork embed`, `artwork normalize`, `duplicate list --type audio`, `duplicate merge`, `duplicate scan`, `move`, `relocate`, `rm`, `suggest`, `tags update`, `upgrade` |
