# HTTP API and progress

See [library creation and opening](library-opening.md) for creating native empty
libraries with `library.create` and opening one or more explicit paths.

See [audio duplicates, stable references, and sync](fingerprints.md) for library registration, fingerprint scans, reference-based batch selection, and audio reuse during sync.

See [companion pairing](companion-pairing.md) for browser sessions approved by a local desktop controller.

## Runtime checks and mutation protection

`GET /v1/system/check` returns runtime facts without selecting or opening a library. Use `?checks=engine_desktop` to select checks, or omit it for all supported checks. Repeated/comma-separated check IDs are accepted and deduplicated. Unknown IDs return `400`. The equivalent job operation is `system.check` with `{"checks":["engine_desktop"]}`; the CLI is `engine-cli system check --json` (`--checks` selects checks).

The response contains `checked_at` (UTC timestamp), `platform`, and a `checks` object keyed by check ID. `engine_desktop` contains `status` (`ok` or `error`), `running` (boolean when known, otherwise `null`), and `pids` (matching process IDs, always an array). Failed checks also contain `error: {code, message}`. A completed HTTP check returns `200` even when a particular check fails; inspect its status rather than treating HTTP success as “safe to edit.”

Desktop detection uses native process snapshots on macOS and Windows and matches the Engine DJ executable name, not command-line substrings. Linux and other platforms always return `status: "ok"`, `running: false`, and empty `pids` without inspecting processes or checking Engine DJ platform availability. The check is an observation, not a library lock or a guarantee that Engine DJ will not start later.

Every CLI/API library mutation obtains a fresh desktop check before backups or undo-history writes. Running or unknown desktop state blocks the mutation; there is no bypass flag. API jobs report `engine_desktop_running` or `engine_desktop_unknown` as structured error codes. Dry runs and read-only operations remain available. The synchronous check endpoint remains available while a mutation job is running.

## Batch entity details

Fetch a UI selection in one request:

```text
GET /v1/tracks?ids=12,34,56
GET /v1/playlists?ids=7,9
```

Repeated `ids` query parameters are also accepted. Equivalent operations are `track.inspect` and `playlist.inspect` with `{"ids":[12,34,56]}`. Equivalent CLI commands are `engine-cli track inspect 12 34 56 --json` and `engine-cli playlist inspect 7 9 --json`.

Each request accepts 1–500 positive numeric library-scoped IDs. Results are `{"items":[{"id":12,"data":{...}}]}` in request order, including repeated IDs. Missing entities return `{"id":34,"data":null,"error":{"code":"not_found","message":"..."}}` without discarding other results. Invalid IDs reject the request; database/query failures fail the whole request. Playlist data includes its track details; track fields are shared with the single-track metadata endpoint. Reads do not create backups or history. `playlist.inspect` now takes an `ids` array instead of `identifier` and returns the batch envelope even for one item.

`playlist.analysis.status` takes a positive `playlist_id` and returns an array of `{"track_id":12,"bpm":true,"key":true,"grid":false,"grid_locked":false}` in saved membership order. It reports a positive analyzed BPM, a saved key, a usable adjusted grid, and the beat-grid lock separately. A missing or unreadable grid counts as missing. Unresolved member origins are omitted. A missing playlist returns `not_found`. `track.analysis.status` returns the same entries for every track in the library in ID order. Both read the current library without creating history or a backup.

Use the local API to control an Engine DJ library from another CLI or a web UI. Close Engine DJ before changing the library.

```sh
engine-cli --lib-dir "$HOME/Music/Engine Library" api serve
```

The server prints its URL and listens on `127.0.0.1:8787`. Use `--port 0` to select an available port. For a browser UI on another origin, allow that exact origin:

```sh
engine-cli api serve --allow-origin http://localhost:3000
```

Other browser origins are rejected. Successful preflight responses allow `GET`, `POST`, `PUT`, `PATCH`, and `OPTIONS`, with `Content-Type` and `Last-Event-ID` request headers. An allowed browser origin can update library names and visibility through `PATCH /v1/library-preferences`. The server has no authentication and is intended for local applications. Global `--no-backup` disables automatic safety snapshots; it does not disable undo history.

The server can start when the configured library directory is absent so clients can discover libraries first. Submit `POST /v1/operations/library.discover` with `{}` to check Music and attached local drives on macOS/Windows, or `{"paths":["/Volumes/My Drive"]}` to check only specified roots. Each root is checked directly and at `Engine Library/` and `Music/Engine Library/`; discovery is nonrecursive and recognizes current `Database2/m.db` files. Legacy root-level databases are ignored. Windows uses the redirected Music folder and fixed/removable drive letters. Automatic scans exclude network drives.

The job result contains `libraries` and `warnings` arrays. Each library has `name` (for example `Local library` or `Drive: PRIME-128GB`), `source` (`local`, `drive`, or `folder`), and absolute `path` and `database` fields. Use `name` as a picker label and `path` as secondary text; names are not unique identifiers. Warnings contain `path` and `message`. Discovery does not select a library, create history, or modify databases. Start the server with the chosen `--lib-dir` to operate on it.

## Approved import and export locations

Enable browsing on `api serve` or `api companion` with repeatable `--browse-music-folder <path>` and `--approve-browse-volume <path>` flags. Alternatively, set `ENGINE_BROWSE_MUSIC_FOLDERS` and `ENGINE_APPROVED_BROWSE_VOLUMES` to lists separated by the OS path-list separator. Each flag overrides its corresponding environment setting. Use canonical absolute paths. Engine checks approved removable volumes against the mounted volumes at startup. A volume that is unavailable at startup or whose identity changes requires a new startup approval.

Request `GET /v1/system/browse?kind=import` for approved places. To list a folder, pass its approved place as `root` and its absolute path as `path`. Use `kind=export` for folders only. Import listings include folders and regular `.xml`, `.m3u`, and `.m3u8` files. Results contain `roots` and `entries`, plus the current `path` and an optional within-root `parent`. Each entry has `name`, `path`, and `directory`. Pass `q` for case-insensitive name search and `after` with the returned `next` value for another page of up to 100 entries.

Browsing excludes hidden and system entries, symlinks, and unapproved nested mounts. It lists names and paths and leaves file contents and library records untouched. The endpoint requires an entirely local request on the standalone server or an explicit [companion browse grant](companion-pairing.md) for a remote browser. Standalone proxies must preserve the original peer and host. Authorization failures return `browse_grant_required`, paths outside scope return `browse_outside_roots`, and inaccessible approved folders return `browse_unavailable`. Existing import and export jobs retain their own validation and review.

## Library state and file lifecycle

`api serve --state-db <path>` selects the machine-local SQLite state database; the default is `$XDG_STATE_HOME/engine-cli/state.db`, falling back to `$HOME/.local/state/engine-cli/state.db`. Keep it outside managed library folders. It stores known paths, cosmetic names, hidden entries, and tombstones for deleted or moved paths. It never replaces Engine's collection databases.

`GET /v1/library-preferences` returns an array of `{path,name,hidden,retired,instance,engine_uuid,registration}`, with identity fields as described in [library creation and opening](library-opening.md); paths that are not currently readable report `registration: "unavailable"`. Clients resolve a remembered `instance` to its path here and reopen it with `POST /v1/libraries` after a server restart. `PATCH /v1/library-preferences` accepts an absolute `path` and optional `name` and `hidden`. The corresponding catalog operations are `library.preferences.list` and `library.preferences.update`, with effect `state`. Hiding changes only sidebar visibility: discovery still reports the library, its media remains intact, and it still participates in shared-media checks. Updating a cosmetic name does not rename any folder or Engine database.

`library.delete`, `library.move`, and `library.media.aggregate` accept an absolute `path`. First submit `dry_run:true`. Their result includes `action`, `path`, optional `destination`, `applicable`, `required_bytes`, optional `destination_free_bytes`, `files`, `affected_libraries`, `unavailable_libraries`, `warnings`, and `plan_token`. Each file supplies its source, optional destination, action, `size`, optional `title`/`artist`, content hash, missing status, and referencing known libraries. Preview does not create snapshots or history. Apply with `dry_run:false` and the reviewed `plan_token`; changes to files, collections, or options invalidate the token. Normal Engine Desktop protection, safety snapshots, and undo apply to execution.

- Delete additionally requires `confirm_path` equal to the complete canonical preview path. It removes `.db` files directly in the library root and `Database2/`, plus files under `Artwork/`. Referenced audio is retained unless `delete_media:true`; `keep_shared:true` retains media referenced by another known library. Recovery history, staging data, other files, and unreferenced audio remain in place. This is not recursive folder deletion.
- Move requires `destination`, an unused path with an existing parent. It moves the complete folder, including its internal media and portable history, preserving collection identity. External audio remains in place. Other libraries referencing media inside the moved folder can lose access; preview lists them. Two tracks that store different paths to one file inside the folder block the move with the `duplicate_track_files` warning. Undo relocates the folder back and refuses an occupied original location, including with force.
- Aggregate uses `mode:"copy"|"move"` and `shared_mode:"copy"|"move"` (both default to copy). It gathers referenced external audio into deterministic paths under `Media/`, then updates this collection's track paths without re-encoding. When moving with `shared_mode:"copy"`, shared files are copied while private files move. Other collections' track paths are never silently rewritten. Engine DJ stores each path once per collection, so when several tracks store different paths to one file, each gets its own copy in its own `files` entry, and copies run before moves.

Shared-file checks cover previously opened or discovered libraries, including hidden ones. Unavailable known libraries are reported; protection conservatively keeps or copies candidate files, while unsafe deletion/moving is blocked. Libraries unknown to this service cannot be checked. Deletion and relocation retire the old registry entry; successful undo reconciles its visibility.

## Metadata cleanup suggestions

`track.suggest` is a read-only job operation shared with the CLI:

```sh
engine-cli track suggest 12 34 --harness codex --json
engine-cli track suggest --playlists 7,9 --harness claude --json
```

Submit `POST /v1/operations/track.suggest` with `{"tracks":["12","34"],"harness":"codex"}` or
`{"playlists":["7","9"],"harness":"claude"}`. Library-scoped endpoints use the same operation and
parameters. Each request accepts exactly one selection array with 1–500 positive
numeric IDs or opaque `eng:<instance>:<kind>:<entity>` references, encoded as strings.
Names, titles, filenames, and paths are not selectors.

Playlist selection uses direct members by default, or includes all descendant
sub-playlists when `include_subplaylists:true` is set. Set `library:true` instead
of `tracks` or `playlists` to check the whole library. Tracks are deduplicated in
first-seen order: selector order, then each playlist's membership order. Every
selected playlist member is processed, even when the total exceeds 500 tracks.
Missing selectors or database failures reject the whole selection before any model
request. Empty playlists return `{"items":[],"processed":0,"total":0}` without launching a harness.

Use `ai.harness.inspect` (read-only) to inspect whether `agent-ask` is satisfied
and whether Codex and Claude Code are installed and signed in, along with each
application's selectable models, reasoning efforts, and thinking modes.

Each `track.suggest` job also persists a saved cleanup report in Engine's state
store (outside the 128-job memory ring, retained for 30 days until dismissed)
and returns its `report_id` alongside `requested_track_ids`, `unfinished_track_ids`,
and `batch_count`. Pass an existing `report_id` to append consecutive >500-track
chunks or unfinished-track retries into the same report, and optional `scope_label`
and `total_tracks` for human-readable report headings. Read saved reports with
`suggestion.list` and `suggestion.get`, or hide one with `suggestion.dismiss`.

Optional `rules` (`fix_case`, `strip_original_mix`, `standardize_feat`, `fill_blank_tags`)
enable explicit cleanup rules; `fill_blank_tags` allows proposing blank `album`,
`genre`, and `year` values while keeping already-filled fields untouched. Before
each batch runs, Engine emits a `type:"progress"` event with `phase:"track.suggest"`,
`step`, `total_steps`, `processed`, and `total`. Each returned item also carries
the track's `filename` and `current` metadata evidence (`title`, `artist`, `album`,
`genre`, `year`).

Install `agent-ask` 2.0.0+ with `engine-cli tool upgrade agent-ask-cli`,
or set `auto_install:true` in the request (`--auto-install` on the CLI).
Claude Code or Codex must already be installed and authenticated on the server computer.
Engine uses the existing harness login without separate provider API keys.

The cleanup request accepts the same native options as `agent-ask`:

| HTTP field | CLI flag | Meaning |
| --- | --- | --- |
| `harness` | `--harness` | Required `claude` or `codex`. |
| `model` | `--model` | Optional native model; omitted uses harness defaults. |
| `effort` | `--effort` | Optional native reasoning effort. Unsupported combinations fail explicitly. |
| `thinking` | `--thinking` | `auto` (default), `on`, or `off`; support depends on harness/model. |
| `harness_config_mode` | `--harness-config-mode` | `inherit` (default) or `clean` to suppress personal/project customization while retaining authentication. |
| `harness_config_file` | `--harness-config-file` | Native Claude settings JSON or Codex configuration TOML file. |
| `harness_home_dir` | `--harness-home-dir` | Alternate native configuration/state/authentication home. |
| `timeout` | `--timeout` | Positive duration per batch, default `5m`. |
| `auto_install` | `--auto-install` | Install or update the managed wrapper when needed; defaults to false. |

These are per-request options, including on library-scoped endpoints. Configuration
paths refer to files on the server computer. Engine runs each fresh harness session
in a disposable OS temporary directory and passes metadata through stdin. Native
configuration, authentication, tool calls and internal retries are handled by
agent-ask and the selected harness. Engine supplies the cleanup prompt and
output schema; callers select tracks and harness settings.

```json
{"tracks":["12","34"],"harness":"codex","effort":"low","harness_config_mode":"clean","timeout":"3m","auto_install":true}
```

Only the selected title, artist, album, filename, and library-scoped track ID are
sent to the model. Audio, artwork, full track paths, and opaque references are not
sent. The cleanup prompt asks for conservative corrections to duplicated artist
prefixes, clearly embedded artists, broken encoding, HTML entities, and whitespace,
while preserving intentional spelling, accents, featured artists, and mix labels.
Metadata strings are treated as data. Model judgments still require user review.

Each completed batch is published immediately in deterministic selection order.
CLI text output prints its items immediately; `--json` writes one newline-delimited
JSON record per batch. An example single-batch record is:

```json
{"items":[{"id":12,"current":{"title":"Artist - Song","artist":"Artist"},"suggestion":{"title":"Song","artist":"Artist","reason":"Removed duplicated artist prefix."}},{"id":34,"current":{"title":"Clean title","artist":null},"suggestion":null}],"processed":2,"total":2}
```

Registered libraries also return each track's stable `ref`. Original database nulls
are retained in `current`; `suggestion:null` means no change was proposed. Each
proposal includes both proposed fields and an explanation. Schema validation and
application checks reject missing, duplicate, or unexpected IDs, incomplete model
responses, unexplained changes, and clearing an existing nonempty title or artist.

Requests use agent-ask structured output in sequential batches of at most
25 tracks and 64 KiB of serialized metadata. A single oversized record fails
selection without truncation. Each batch has a five-minute deadline by default,
overridden by `timeout`. Cancellation interrupts the wrapper so it can stop the
harness. A failed or cancelled batch stops further calls and retains every
previously completed batch. CLI output already delivered remains valid; the
command exits nonzero. HTTP jobs finish as `failed` or `cancelled` with the stable
error code and all completed suggestions still present in `result`.

For web clients, subscribe to `GET /v1/jobs/{id}/events`. Each validated batch
produces an SSE `event: progress` whose data has `type:"result"`,
`phase:"track.suggest"`, and `result:{items:[...],processed:25,total:60}`.
`items` contains only that batch; `processed` is cumulative and `total` covers
the complete deduplicated selection. Append these items as they arrive. Events
retain the shared `job_id`, increasing `sequence`, and monotonic `percent`.
Progress advances after each batch; 100 is reserved for successful completion.

`GET /v1/jobs/{id}` exposes the accumulated `result` after the first batch while the job is running,
as well as after success, failure, or cancellation. It contains every completed
item and the same counts. Failed or unfinished batches do not contribute items
or increment `processed`. An empty playlist still succeeds with zero counts.
There is no repeated cumulative result on the CLI or SSE stream at completion;
the terminal event reports completion or failure, and the job status retains
the accumulated report. Normal job retention rules apply.

Use `Last-Event-ID` to resume SSE without replaying batches. If the event cursor
expires, fetch job status to recover every completed suggestion, then reconnect
using its `progress.sequence`; completed results survive event-buffer expiry.
If a batch's `processed` count exceeds the number of items accumulated locally,
recover from job status instead of treating the replayed tail as complete.

Suggestions create no library changes, backups, or history and remain available while
Engine DJ is running. To apply a reviewed correction, use `track.update` with explicit
fields; normal mutation guards, snapshots, and undo apply to that separate operation.

## Submit, observe, cancel

The active-write listing is available while a library write holds the collection barrier.
Each entry has an opaque `activity_id`, `operation`, `state`, `created_at`, and, when
execution begins, `started_at`. The ordinary job response provides the same `activity_id`
for correlation. The listing omits submission parameters, results and job IDs. An activity
ID does not authorize status, event or cancellation requests. Edit-capable Desktop
companion sessions may read the listing for their paired library.


| Request | Response |
| --- | --- |
| `GET /v1/operations` | Operation names, parameter types, required fields, whether each operation changes the library, and `limits`: the most items each list parameter accepts in one job |
| `POST /v1/operations/{operation}` | `202` with a job object and a `Location` header pointing to its status |
| `GET /v1/jobs/active-writes` | Queued and running collection and library-file writes for this library, in submission order |
| `GET /v1/jobs/{id}` | Current state, latest progress, and result or error |
| `GET /v1/jobs/{id}/events` | Server-sent events, including retained events followed by live events |
| `POST /v1/jobs/{id}/cancel` | `202` with current status; requests cancellation |
| `GET /v1/tracks/revision` | Opaque collection change signal for refreshing visible tracks |
| `GET /v1/tracks/{id}` | Track metadata with JSON values and nulls |
| `GET /v1/tracks/{id}/audio` | Original local audio; supports `HEAD` and HTTP byte ranges for seeking |
| `GET /v1/tracks/{id}/beatgrid` | Saved Engine beat-grid anchors with `locked`, or `{"grid":null}` when analysis is absent |
| `GET /v1/tracks/{id}/waveform` | Read-only low, mid and high waveform levels measured from the audio, 105 a second |
| `GET /v1/tracks/{id}/performance` | Read-only saved hot cues and loops with native slots, names, colors, and positions in seconds |
| `GET /v1/tracks/overviews?ids=1,2` | Engine's stored overview waveforms for 1–500 tracks in request order; see [Stored overview waveforms](#stored-overview-waveforms) |
| `GET /v1/sessions` | Played sessions from Engine's play history, newest first; see [Play history](#play-history) |
| `GET /v1/sessions/{id}` | One played session with its plays in recorded order |

Stopping a file-tag or cover write (`track.tags.edit` or `track.artwork.write`) lets the current file finish and skips later files. While the stop is pending, the job reports `stop_requested: true`. Its `progress.files_written` counts confirmed writes from zero and stays available through child progress and terminal events. The separate `processed` count includes failed attempts. Completed writes remain undoable.

Every operation, including reads, runs as a job. Submit a JSON object with `Content-Type: application/json`; use `{}` when there are no parameters. Unknown fields and missing required parameters are rejected before the job starts. Requests are limited to 1 MiB, with additional space for an 8 MiB base64-encoded image on `track.batch.update`. A list parameter longer than its catalog `limits` entry, for example 501 `identifiers` for `track.batch.update`, is refused with `400` and `batch_limit_exceeded`, so a client can split the selection into consecutive jobs. A `track.batch.find-replace` with `mode: "regex"` whose `find` is not a valid Go regular expression is refused with `400` and `metadata_find_pattern_invalid`; in literal mode the same characters are text. Other invalid requests use `invalid_parameters`.

```sh
curl -sS http://127.0.0.1:8787/v1/operations

curl -sS -H 'Content-Type: application/json' \
  -d '{"identifier":"42","query":"Artist Track extended mix","clear_timing":true}' \
  http://127.0.0.1:8787/v1/operations/track.upgrade
```

Use the returned job `id` in the following commands:

```sh
job_id=REPLACE_WITH_RETURNED_ID
curl -N "http://127.0.0.1:8787/v1/jobs/$job_id/events"
curl -sS "http://127.0.0.1:8787/v1/jobs/$job_id"
curl -sS -X POST "http://127.0.0.1:8787/v1/jobs/$job_id/cancel"
```

Jobs move from `queued` to `running`, then `succeeded`, `failed`, or `cancelled`. Read jobs run concurrently with each other and with non-collection writes, such as staging fetches and tool installs. Every dry run (`dry_run:true`) is scheduled as a read, whatever its apply would change: it never waits in the write queue, runs alongside other reads, and can be cancelled like any job.

All writes run one at a time across opened libraries, including `library.backup`, applied `migrate.export` and `playlist.export`, `library.fixture.capture`, and requests with `auto_install:true`. Backup, export, and fixture capture retain their catalog `read` effect because they leave the source collection unchanged and create no source-library undo history.

Collection writes, restore, sync, and filesystem writes whose collection involvement is not yet resolved exclude read jobs. Bound parameters determine scheduling: a fetch with `import:true` excludes reads, while fetching only into Staging permits them. A pending collection writer blocks new reads until it finishes; jobs waiting for access remain `queued` and can be cancelled.

Engine database connections wait up to five seconds for SQLite locks. Direct track, playlist, artwork, beat-grid, staging, and library-listing reads, library opening, and preference responses share the collection barrier with jobs, so they cannot overlap restoration or other collection writes. Audio requests release that protection after resolving and opening the file, before streaming to the client; playback does not hold up collection writes. Waiting reads observe request cancellation. Operation catalog, job status/events, and system checks remain available while collection access is blocked.

Backup restoration enumerates every database and artwork folder before changing live files. Missing optional folders are allowed when the snapshot contains a database; unreadable folders and snapshots without databases fail with `backup_unavailable`, leaving the live files unchanged during validation. Later copy failures still fail the operation and retain the normal undo guarantees.

A disconnected client does not cancel its job. Cancellation is cooperative and can leave completed changes; use library history to inspect and undo changes. Shutdown requests cancellation and waits for workers.

A failed or cancelled collection or file operation that leaves its captured state
unchanged, with no recorded moves, relocation, or pending recovery, creates no
undo record and does not replace the latest undo target.
This includes stale import reviews and queue-owned staging refusals. Failures
with partial database or file changes, recorded file moves, library relocation, or pending recovery keep
their history record; inspect that record before retrying or undoing.

The job's `result` depends on the operation. Track fields use JSON values and `null` for missing metadata. Collection tracks include `hasArtwork`: true when inline artwork bytes or a nonempty regular cache file exists, false when absent (including dangling artwork IDs), and null when availability cannot be determined. Collection lists, single/batch inspection, and playlist tracks share this field. Collection tracks also include `playlistIds`, described under [Library, playlist, and track operations](#library-playlist-and-track-operations), which also lists mutation results; those report changed IDs and paths rather than track objects. Availability checks read artwork catalogue metadata in one batch and reuse filesystem observations for shared covers; they do not load image bytes. A mutation can return a `history_id` identifying its undo record. When a terminal event becomes visible, the final job result and state are also available.

### Track a write across a lost response

The local `api serve` daemon exposes a request ID protocol for scheduled writes. These routes also work below an opened library's URL. All opened libraries on a daemon share its epoch, and admission records share a namespace across processes using the same state file.

| Route | Response |
| --- | --- |
| `GET /v1/requests` | `200` with `{"version":1,"epoch":"9f2c41d07ab3e655","track_upload":true}`. The optional `track_upload` flag advertises the keyed multipart route. A daemon with no usable epoch returns `503 request_store_unavailable`. Servers without this contract return the plain-text router `404`. |
| `POST /v1/requests/{id}/operations/{operation}` | Uses the usual operation body. First admission durably records the ID before dispatching the write. The `202` job includes `request_id` and its usual `Location` header. A duplicate returns `409` with a `record` alongside `error`. An ID from a different epoch returns `409` with the current `epoch` alongside `error`. |
| `PUT /v1/requests/{id}/tracks/{track}` | Uses the same artwork and metadata parts as `PUT /v1/tracks/{track}`. The job and conflict responses follow the same contract as the keyed operation route. A known request returns its record before track lookup or upload parsing. |
| `POST /v1/requests/{id}/close` | Takes no body and returns the record for that ID. If the ID was never admitted and Engine can prove that, this permanently closes it. This never cancels an admitted job. |

An ID is exactly 48 lowercase hexadecimal characters. Use the 16 characters of the current epoch followed by 32 characters from 16 cryptographically random bytes. Save the ID and its endpoint before sending the write. If a matching job or record does not come back, close that same ID on the original endpoint before deciding what happened. Match the returned ID before using the response. Treat IDs as secrets and omit them from logs and diagnostics. The ordinary operation and upload routes still accept jobs without an ID. Reads and pure previews do not use this protocol.

A record contains `id`, `status` and, when available, `job_id`, `history_id` or `error_code`.

| Status | Meaning |
| --- | --- |
| `closed` | Engine proved that no job was admitted under this ID. The ID can never start a job. |
| `active` | This endpoint still holds the admitted job. Read the job using `job_id` at the same endpoint. |
| `succeeded`, `failed`, `cancelled` | Engine recorded the terminal job state. A `history_id` on a failed or cancelled job means that History recorded changes before it finished. |
| `unknown` | Engine recorded an admission but has neither a terminal record nor the job on this endpoint. Inspect results or History before issuing another write. |

A clean shutdown seals the epoch after its workers exit. A missing record in a sealed epoch proves that the ID never ran. A missing record in another daemon's unsealed epoch or in a pruned epoch is unverifiable. Engine prunes epochs untouched for at least 30 days at startup and refuses new IDs at the store's 200,000-record cap. A store error or unverifiable response cannot establish whether a previous copy was admitted.

## Metadata refresh outcomes

`library.refresh` refreshes embedded tags and file sizes and scans for unindexed
audio. Missing files are counted; unreadable or malformed embedded tags leave
their metadata unchanged while file-size updates can still proceed. Unexpected
file inspection, database write, and directory enumeration errors stop the job.
Stored absolute audio paths are refreshed at their original location, including
external drives; relative paths resolve from the library directory. Refresh
preserves stored paths and scans only the library directory for unindexed audio.

A failed or cancelled refresh can retain a partial `result` with `totalDbTracks`,
`updatedCount`, `missingCount`, `unindexedCount`, and any `unindexedPaths` found so
far. `updatedCount` counts saved updates only; the other counts can be incomplete.
The job remains failed or cancelled. Its `history_id`, when present, identifies
the saved changes for review and `library.undo`; partial results do not authorize
automatic retry. Initial failures before track enumeration can have no result.

The equivalent `engine-cli library refresh` command prints these partial counts
before returning an error. Agent output uses `status: incomplete` and
`error_code`; successful runs retain `status: complete`. Both modes include the
undo `operation_id` when changes were saved.

## Failure codes

Request and job errors use `{code,message}`. The code is the stable consumer contract; `message` is diagnostic text and must not be displayed directly in a user interface. Map known codes to user-friendly guidance and use a safe generic message for unknown codes. Do the same for partial failures inside results and upstream progress details.

Progress events, acquisition results (including per-track, tag-file, and dependency failures), staged items, import and migration failures, and newly recorded history entries retain string-valued `error` and add `error_code`. Saved migration state pairs `errorMsg` with `error_code`. Successful records omit the code. Persisted records written before codes were introduced may lack it; consumers must handle that as an unclassified failure without displaying the diagnostic text.

| Code | Meaning and recovery |
| --- | --- |
| `invalid_request` | The request body is invalid. Correct it before resubmitting. |
| `unknown_job` | This endpoint does not hold that job. Close its request ID to reconcile a tracked write. |
| `unavailable` | The server could not start the job. Close the ID to reconcile a tracked write. |
| `invalid_request_id` | The ID must contain 48 lowercase hexadecimal characters. |
| `request_not_a_write` | The operation is a read or pure preview. Use the ordinary operation route for it. |
| `request_epoch_mismatch` | The ID belongs to a different epoch. The response includes the current epoch. Reconcile the original ID. |
| `request_closed` | The ID can never start a job. The response includes its closed record. |
| `request_already_admitted` | Engine already admitted this ID. The response includes its record. |
| `request_unverifiable` | The store cannot establish whether Engine ever admitted this ID. |
| `request_store_unavailable` | Engine cannot use the request store or has no live epoch. Check again before taking another action. |
| `request_store_full` | The store cannot record a new ID. Known records can still be reconciled. |
| `library_not_found` | The configured library database is absent. Add or connect the library on the server computer, then refresh. No database is created by this read. |
| `library_refresh_write_failed` | Refresh stopped because a track update could not be saved. Check library access, then review the partial result and history before retrying or undoing saved changes. |
| `library_refresh_stat_failed` | Refresh could not inspect an audio file. Check its drive and access permissions, then review the partial result before retrying. This is not counted as a missing file. |
| `library_refresh_scan_failed` | Refresh could not finish scanning the library folder. Restore access and review the partial result before retrying; earlier track updates remain saved. |
| `library_unavailable` | The library could not be opened, or its folder is missing because its drive is disconnected. Reconnect the drive, then try again. |
| `overview_unavailable` | Engine has not stored an overview waveform for this track; Engine DJ builds one when it analyzes or loads the track. Draw no preview. |
| `invalid_overview` | The stored overview waveform is damaged or truncated. Draw no preview; analyzing the track in Engine DJ rewrites it. Nothing is changed by this read. |
| `playlist_not_empty` | The folder contains ordinary child playlists or saved Smartlists. Inspect its contents before explicitly choosing recursive removal (`force:true` or `playlist rm --force`). Nothing is removed by this refusal. |
| `smartlist_repair_stale` | The collection or retained history no longer matches the reviewed repair token. Preview again and review the current named actions before applying. |
| `smartlist_repair_ambiguous` | Native saved-playlist identity or history is contradictory. Preserve the collection and history for investigation; names alone cannot select a repair target. |
| `smartlist_repair_pending` | An interrupted saved-playlist repair has retained publication intent. Close Desktop and explicitly run `library.smartlist-repair.recover`; preserve all evidence if recovery validation refuses. |
| `file_tags_plan_stale` | A file changed since the reviewed tag edit was planned. Review again and write the new plan. Nothing was changed. |
| `file_tags_unchanged` | The files already have the reviewed values. Nothing was changed. |
| `invalid_tag_date` | A tag date is not `YYYY`, `YYYY-MM` or `YYYY-MM-DD`. Nothing was read or changed. |
| `artwork_import_plan_stale` | A file or library cover changed since the cover import was reviewed. Review again and import the new plan. Nothing was changed. |
| `artwork_import_unchanged` | The library already shows the files' covers. Nothing was changed. |
| `file_no_artwork` | The audio file has no embedded cover to use. |
| `move_plan_stale` | The track, its file or the destination changed since the move was reviewed. Review again; nothing was moved. |
| `move_target_exists` | Another file already has the destination's name. Choose another name or folder; nothing was moved. |
| `move_unchanged` | The file is already at the destination. Nothing was moved. |
| `move_source_missing` | The track's audio file is missing, so it cannot move. Find moved files first; nothing was moved. |
| `move_shared_file` | Another known library uses this file, and moving it would break that library. Nothing was moved. |
| `move_shared_unknown` | A known library could not be read to check whether it uses this file. Make it available or remove it; nothing was moved. |
| `folder_outside_roots` | The folder is outside the library's folder and the computer's Music folder, which are the only places a track's audio moves to. |
| `tag_copies_stale` | A track or file changed since the tag-copy fold was reviewed. Review again and apply the new plan. Nothing was changed. |
| `tag_copies_none` | The reviewed tag-copy fold has nothing to fold. Nothing was changed. |
| `permission_denied` | File access was denied. Check permissions on the server computer. |
| `resource_not_found` | A required file is missing. Restore access or choose another file. |
| `backup_unavailable` | A backup folder could not be enumerated or the snapshot contains no databases. Check the backup drive and folder permissions before retrying. No live files were changed by the failed validation. |
| `playlist_import_unavailable` | The server-local playlist file cannot be opened. Check its path and permissions. |
| `playlist_import_format` | The source is not a supported local M3U/M3U8 playlist or exceeds its limits. HLS playlists and remote media URLs are unsupported. |
| `playlist_import_encoding` | The selected encoding cannot decode this playlist. M3U8 requires UTF-8; choose an explicit supported encoding for M3U. |
| `playlist_import_empty` | The file contains no media entries. Choose a populated playlist. |
| `playlist_import_target` | The new name or parent is invalid, or that parent already contains a playlist with this name and `unique_name` was not set. |
| `playlist_import_stale` | The reviewed plan no longer matches the source, selected options, or collection. Review again before applying. |
| `playlist_import_unresolved` | No tracks match, or unresolved entries remain without explicit skip permission. Resolve them or review with `skip_missing:true`. |
| `migrate_export_scope` | The export scope names a playlist or track that is not in the source library, mixes playlists and tracks, or exports tracks without a playlist name. Review again with a valid scope. |
| `migrate_export_plan_stale` | The source library, a reviewed track's file or the scope changed since the export was reviewed. Review again; nothing was written. |
| `migrate_export_nothing` | No track in the scope can be exported: every one is unavailable, streaming or lacks beat data. Nothing was written. |
| `migrate_export_space` | The destination volume has less free space than the reviewed export copies. Free space or choose another destination; nothing was written. |
| `migrate_export_resume_changed` | The original export scope, destination XML or previously exported audio changed. Open a new export review. |
| `rekordbox_import_invalid` | Choose a server-local Rekordbox XML file, a new root name, and supported omission/reuse policies. |
| `rekordbox_import_media` | An import source is not a regular audio file. Choose accessible local media. |
| `rekordbox_import_target` | Choose an unused name for the new import root, or an existing parent playlist, in a destination library with native identity. Existing playlists are never replaced. |
| `rekordbox_import_stale` | The XML, audio observation, source mappings, destination or reviewed options changed. Review again. |
| `rekordbox_import_review_required` | Resolve blocked sources or explicitly review the required skip, reuse and source-only policies before applying. |
| `play_history_unavailable` | The library has no play history database yet. Engine DJ creates it when tracks are played; listing sessions reports `available:false` instead. |
| `play_history_unreadable` | The play history database exists but cannot be read. Check the library drive and permissions; the history is never repaired or changed. |
| `invalid_session` | The session ID is not a positive number. |
| `session_not_found` | The played session is no longer in the history. Refresh the session list. |
| `session_import_target` | The new name or parent is invalid, or that parent already contains a playlist with the explicitly chosen name. |
| `session_import_stale` | The reviewed plan no longer matches the session, selected options, or collection. Review again before applying. |
| `session_import_unresolved` | No played track is in the library, or the whole-session review has missing tracks without `skip_missing:true`, or an exact selection is empty, missing, or selects a track twice. |
| `playlist_export_target` | Choose an existing playlist and a new absolute destination in an existing server folder, or for a folder export an existing folder with existing playlists, or tracks and a name. |
| `playlist_export_exists` | The destination already exists, including a directory or symbolic link. Choose a new filename; nothing is overwritten. |
| `playlist_export_resume_changed` | The remaining playlist filenames changed since the export stopped. Open a new export review. |
| `playlist_export_format` | The destination is not M3U/M3U8 or a media path cannot be represented unambiguously. |
| `playlist_export_encoding` | The selected encoding cannot represent the metadata or media paths. M3U8 requires UTF-8. |
| `playlist_export_order` | Saved membership links are malformed or an origin resolves ambiguously. Repair the playlist in Engine before exporting. |
| `playlist_membership_order_invalid` | Saved playlist membership links are malformed or a track origin resolves ambiguously. Repair the playlist in Engine before browsing or changing its order. |
| `playlist_reorder_target` | The selected playlist no longer exists. Refresh the playlists before choosing the target again. |
| `playlist_reorder_view` | The shown rows, selected rows, direction or drop gap no longer match the saved playlist order. Refresh and select the tracks again. |
| `playlist_reorder_stale` | The reviewed library, playlist, membership identities or move changed. Review the current order again before applying. |
| `playlist_reorder_unchanged` | The reviewed move does not change the order. Choose a different position for the selected tracks. |
| `playlist_export_source` | The `source` library folder holds no readable Engine library. Choose a library on this computer. |
| `playlist_export_unavailable` | Unavailable memberships remain without explicit reviewed skip permission. |
| `playlist_export_stale` | The reviewed options, destination, membership order, metadata, or media availability changed. Review again. |
| `playlist_export_write` | Creating, writing, syncing, or closing the new file failed. Inspect the destination before retrying; cleanup is best-effort. |
| `upgrade_replacement_below_minimum` | Upgrade refused: the original meets the quality minimum and the replacement does not. The failed job's result compares both files. |
| `upgrade_lower_bandwidth` | Upgrade refused: neither file meets the quality minimum, neither falls short only of its bitrate floor, and the replacement's measured cutoff is at least 0.5 kHz lower. The failed job's result compares both files. |
| `upgrade_not_longer` | Upgrade refused: neither file is better on quality and the replacement is not more than 1 s longer. The failed job's result compares both files. |
| `upgrade_replacement_below_floor` | Upgrade refused: the replacement measures under the 16 kHz every replacement needs. Try another source. |
| `upgrade_replacement_silent` | Upgrade refused: the replacement is digital silence. Try another source. |
| `upgrade_unsupported_format` | Upgrade refused: the replacement's format is one Engine DJ cannot play, such as Opus; audio is never re-encoded. Try another source. |
| `tool_unavailable` | A required managed tool is not installed or cannot run. Install it with `tool.upgrade`. |
| `tool_outdated` | An installed managed tool is older than the release providing Engine's machine interface, reports an unrecognized version, or lacks that interface. Update it with `tool.upgrade`. |
| `tool_install_failed` | Downloading or installing a managed tool release failed, through `tool.upgrade` or `auto_install`. Check the connection and retry. |
| `tool_failed` | A dependent music tool reported a failure, including partial result failures. Check the tool and retry. |
| `dependency_check_incomplete` | One or more tool dependency checks could not establish every requirement or installed version. Repair the affected tool, inspect again, and review any successful mutation receipts before retrying. |
| `batch_failed` | Every file in a multi-file media request failed. Each entry's `error_code` explains its file. |
| `suggestion_selection_failed` | A selected entity is missing, unreadable, or has oversized metadata. Refresh the selection before retrying. No model result is applied. |
| `harness_unavailable` | The selected Claude Code or Codex executable is unavailable; install and authenticate it on the server computer. |
| `unsupported_option` | The harness/model does not support a requested option. Choose a supported setting. |
| `configuration_failed` | Native harness configuration could not be prepared. Check the supplied configuration paths. |
| `harness_failed` | The native harness call failed. Check its login, configuration, and connectivity. |
| `invalid_input`, `invalid_schema`, `input_invalid` | agent-ask rejected the supplied data or schemas. These are generated by Engine; report persistent failures. |
| `output_invalid` | agent-ask rejected the harness response, or Engine received an invalid wrapper result. Retry or choose another model. |
| `output_failed` | The wrapper or CLI could not write a batch result. Check the output destination; results already delivered remain valid. |
| `llm_response_invalid` | A batch failed identity or metadata checks. Completed earlier suggestions remain available; review them before retrying unfinished work. |
| `library_busy` | Another connection, such as Engine DJ Desktop or another write, kept an Engine database busy or locked past its busy timeout. Nothing was changed; retry when it is free. |
| `undo_conflict` | A non-forced undo found a later change to the same data. Nothing was undone; preview the undo to see the later changes. |
| `metadata_find_pattern_invalid` | `find` of a `track.batch.find-replace` or `track.batch.transform` step with `mode:"regex"` is not a valid Go regular expression. Nothing started; correct the pattern, or match literal text. |
| `metadata_split_artist_empty` | A `split_artist_title` step would leave Artist empty on that track; the row starts excluded and does not block other tracks. |
| `album_artwork_missing_album` | The source track has no album title. |
| `album_artwork_missing_cover` | The source track has no stored library cover. |
| `album_artwork_missing_artist` | The source file has no readable, unambiguous album-artist tag. |
| `album_artwork_too_many_tracks` | More than 500 other library tracks have this album title. |
| `album_artwork_plan_stale` | Review the current album and cover again before applying. |
| `album_artwork_unchanged` | None of the verified tracks need this cover. |
| `metadata_edit_stale` | The tracks or the edit changed since the reviewed `track.batch.update` plan. Review again before applying; nothing was changed. |
| `metadata_edit_unchanged` | The reviewed `track.batch.update` plan changes nothing: the tracks already have these values. Nothing was changed. |
| `invalid_artwork` | The artwork could not be read or prepared. Choose a supported image within the size and pixel limits. Nothing was changed. |
| `merge_nothing_selected` | A `track.duplicate.merge` names no track to remove. Nothing was changed. |
| `merge_keeper_missing` | The track to keep is no longer in the collection, for example because it was merged or removed since the scan. Nothing was changed; scan again. |
| `merge_track_missing` | A track to remove is no longer in the collection, for example because it was already merged. Nothing was changed; scan again. |
| `merge_track_repeated` | A track is listed more than once, or as both the keeper and a track to remove. Nothing was changed. |
| `merge_not_duplicate` | A track to remove is not a duplicate candidate of the keeper by metadata or audio fingerprint. Nothing was changed; scan audio before merging recordings with different metadata. |
| `merge_identity_missing` | The keeper or a track to remove has no persistent Engine identity to carry over. Nothing was changed. |
| `merge_timing_outside_group` | `performance_from` names a track outside the merge; the cues, loops and grid must come from the keeper or a track being merged. Nothing was changed. |
| `merge_timing_missing` | The keeper or selected `performance_from` track has no performance data row to transfer. Nothing was changed; repair performance data first. |
| `duplicate_merge_plan_stale` | One or more tracks, playlists, colors, or performance records changed since the duplicate merge review. Review again before applying; nothing was changed. |
| `duplicate_merge_plan_applied` | The submitted duplicate merge `plan_token` was already applied. Nothing was changed. |
| `invalid_selection_token`, `selection_expired`, `selection_mismatch`, `candidate_not_listed` | A fetch or upgrade continuing a `track.candidates` or `mix.candidates` selection was refused before downloading. Search again for an expired or mismatched selection; choose a listed candidate otherwise. |
| `batch_limit_exceeded` | A list parameter holds more items than the operation's catalog `limits` allow in one job. Nothing started; split the selection into jobs of at most that many items. |
| `restore_plan_stale` | The backup, the library's history or its companion stores changed after a restore was reviewed, so its `plan_token` no longer matches. Nothing was restored; review it again. |
| `history_recovery_required` | An interrupted history entry awaits recovery, or this operation was interrupted and its own pending entry is the job's `history_id`. Engine refuses every other write and every other undo, dry runs included, until the pending entry is recovered with `library.undo` and `force:true`; that entry's own dry run reviews what recovery restores. |
| `undo_plan_stale` | The library or its history changed after an undo was reviewed, so its `plan_token` no longer matches. Nothing was undone; review it again. |
| `undo_shared_audio` | Undo would change the size of audio another known library uses, or Engine could not check all known libraries for references. The file and collections are untouched, including for `force:true`. |
| `timed_out` | The operation exceeded its deadline. Check the connection and retry. |
| `cancelled` | Work was cancelled. Completed changes may remain. |
| `operation_failed` | Unclassified failure. Inspect current state before retrying. |
| `fixture_capture_invalid_input` | The offline input layout, database family, or metadata is unsupported or unsafe. Correct the handover and choose a new output directory. |
| `fixture_capture_input_changed` | An input identity, path inventory, or file content changed during capture. Stop writers and prepare a complete offline handover before retrying. |
| `fixture_capture_output_exists` | The output path already exists. Preserve it and choose a different new directory. |
| `fixture_capture_failed` | Recovery, export, or comparison failed. Preserve incomplete private output for investigation before retrying into a new directory. |
| `invalid_response` | Engine could not encode a response. Refresh or update Engine. |
| `no_beat` | Analysis found no steady beat, as in ambient or spoken audio. Set the grid with tap tempo instead. |
| `no_key` | Analysis found no musical key, as in silent or percussion-only audio. Set the key manually. |
| `audio_too_short` | The audio is shorter than analysis needs. |
| `audio_unavailable` | The track's audio file could not be read or decoded. Check the file and FFmpeg on the server computer. |
| `analysis_failed` | Analysis produced no usable result. Retry or set the value manually. |
| `beatgrid_missing` | The track has no saved beat grid to edit. Analyze its beat grid first. |
| `beatgrid_invalid` | A supplied or saved grid is inconsistent. Start again from the saved grid. |
| `beatgrid_edit_invalid` | The edit or its fields are invalid. Choose a supported edit and values. |
| `beatgrid_tempo_range` | The edit would leave a tempo outside 30–250 BPM. |
| `beatgrid_half_unaligned` | A tempo marker sits between the beats of the halved tempo. Move or remove it before halving. |
| `beatgrid_marker_exists` | A tempo marker already sits on that beat. Choose another beat. |
| `beatgrid_locked` | Engine DJ has locked this beat grid. Unlock it in Engine DJ before editing. |

Existing request validation, origin protection, missing-entity, media, and desktop-check codes keep their meanings. Job status and its terminal progress event report the same failure code. Error classification follows wrapped Go error causes, not diagnostic message strings.

## Offline Desktop fixture capture

Submit `POST /v1/operations/library.fixture.capture` with required server-side string paths `before`, `after`, and `out_dir`. The equivalent CLI command is `engine-cli library fixture capture --before <folder> --after <folder> --out-dir <new-directory> --json`. Inputs must be an explicitly offline handover after Desktop has quit; the output directory must be new and outside both inputs. Matching observations do not guarantee a coherent live copy.

The shared capture primitive archives both complete input file inventories through retained read-only handles before opening SQLite on separate working copies. It preserves observed database, WAL, SHM, and journal files, recovers only the working copies, and exports standalone snapshots, typed table values, and native Smartlist/Playlist/PlaylistEntity row changes. Original inputs are never opened by SQLite. Text/blob values retain base64 bytes and SQL storage types; unsupported invalid UTF-8 schema metadata is refused. Capture does not evaluate Smartlist rules or infer screenshot memberships.

The result contains the before/after file inventories, offline scope, and privacy warning; output is written to the requested `out_dir`. Use ordinary job status, SSE, and cancellation endpoints; queued cancellation creates no output. Cancellation or failure after output creation retains incomplete evidence. Output contains unsanitized private data and must be reviewed before publication. This operation needs no selected library, registers no input library, enrolls no companions, and creates no normal backup or Undo record. Its output writes use the native write queue while its source access retains the shared read token. Native cancellation, timeout, permission, and missing-file codes remain intact alongside the fixture-specific codes above.

## Library sync previews

Submit `library.sync` with explicit library paths and exactly one scope:

```json
{
  "source": "/Music/Engine Library",
  "destination": "/Volumes/DJ_USB/Engine Library",
  "scope": {"playlist_ids": [42]},
  "dry_run": true,
  "mirror": false,
  "conflict": "error",
  "media": "changed"
}
```

Use `{"root":true}` for whole-library scope, including unassigned tracks, smartlist definitions, and the prepare queue. Playlist IDs refer to the source. The playlist scope includes descendants; ancestors are copied only as needed for hierarchy. For existing destination playlists, optional `playlist_map` entries contain numeric `source_id` and `destination_id`. No names are used to match entities. Both libraries must already exist and use verified schema 3.0.2 with distinct UUIDs. A library that records another database version, or none, is refused with `sync_source_schema_unsupported` or `sync_destination_schema_unsupported`; the message names the library.

The preview result contains `applicable`, `plan_token`, `summary`, `changes`, `conflicts`, and `warnings`. Each change identifies its entity type, stable identity, action, and available source/destination numeric IDs; labels are display-only. The summary reports track/playlist additions, updates and removals, file-copy counts, bytes to copy/preserve, available bytes, and estimated required space including database snapshots. A successful preview job may have `applicable:false`: show its conflicts before allowing application. Every conflict, and every change with a reason, carries a stable `code` beside its human-readable `reason`; clients explain conflicts from the code because reasons can include file system details. Conflict codes: `sync_insufficient_space`, `sync_audio_unverified`, `sync_audio_ambiguous`, `sync_source_track_missing`, `sync_source_audio_missing`, `sync_diverged`, `sync_destination_changed`, `sync_destination_audio_required`, `sync_destination_audio_shared`, `sync_destination_outside_library`, `sync_destination_path_taken`, `sync_destination_reserved`, `sync_destination_escapes`, `sync_destination_symlink`, `sync_destination_unreadable`, `sync_playlist_track_unresolved`, and `sync_playlist_title_conflict`. Reused destination audio is reported as a `reuse` change with code `sync_audio_reused`.

Apply by submitting the same request with `dry_run:false` and the returned `plan_token`. An outdated token fails before backups or mutation. Apply recomputes the comparison even without a token. Dry runs never create backups, history, media, or sync-state files. Unchanged repeated applications return no operation ID when the baseline is current.

Root sync interprets source Smartlist links using the source's recorded native playlist identities and retained history. It reconnects proven links in the comparison and omits rows that repair would remove, without repairing or enrolling the source. Playlist-only scope does not copy source Smartlists. Both scopes validate the complete final destination graph, including retained destination-only Smartlists, after playlist mapping, conflict selection, and mirroring. An unresolved final parent or sibling chain makes the plan inapplicable; sync does not invent an order or silently delete retained rows to make the graph fit. Opaque rule values and unchanged nullable fields are preserved.

Source observation leaves native database rows, history, and media unchanged. SQLite may create WAL/SHM coordination files and update their containing directory's metadata even when its connection is read-only. A source without the required coordination-file access refuses observation; sync does not checkpoint it or bypass native locking.

The summary adds `smartlists_added`, `smartlists_updated`, and `smartlists_removed` for the sync itself; `source_smartlists_reconnected` and `source_smartlists_omitted` describe source interpretation only. `destination_smartlists_reconnected` and `destination_smartlists_removed` describe prerequisite destination repair separately. Source-only changes use `reconnect` / `omit` with codes `sync_source_smartlist_reconnected` / `sync_source_smartlist_omitted`. Destination preparation uses `prepare-reconnect` / `prepare-remove` with codes `sync_destination_smartlist_reconnected` / `sync_destination_smartlist_removed`; those repairs precede the sync's Before snapshot. Link changes caused by the final destination layout use `sync_smartlist_reconnected`. Always use each change's display label alongside its stable identity.

Structural conflict codes are `sync_playlist_graph_invalid`, `sync_smartlist_link_unresolved`, `sync_smartlist_parent_removed`, `sync_smartlist_graph_invalid`, and `sync_smartlist_constraint_conflict`. The last code means the planned saved rows violate a declared destination table constraint, such as equal non-NULL name and parent-path values; preview checks those rows using SQLite with the observed table definition, preserving native NULL and storage-class semantics. Conflict winner options cannot resolve these structural conflicts. `sync_preview_stale` requires another preview; the token binds original source rows and retained repair evidence even when their projected rows are equal. `sync_conflicts` refuses an inapplicable apply. `sync_destination_validation_failed` means actual saved rows or the final graph differed from the reviewed plan after native triggers; the native transaction is rolled back. Inspect any retained operation/repair result before retrying.

Apply finishes its source native/history snapshot and an initial destination preview before acquiring destination replacement ownership. An initially stale or conflicting request creates no destination history. It checks Desktop again, takes the destination History owner, then reserves the native generation to revalidate the accepted comparison, including for tokenless application. Stale or conflicting plans refuse before repair or safety backup. Accepted destination repair completes before backup and the sync Before snapshot; Undo of sync preserves that prerequisite repair. The final write transaction rechecks the destination and validates actual complete Smartlist rows and playlist topology before committing. Source audio and companion revisions retain their existing checks during application.

Default `conflict:"error"` refuses divergent edits. Explicit `source` or `destination` chooses the winning side of a conflict. Destination-only changes remain unless mirroring requires reconciliation. Default `media:"changed"` copies missing/changed audio; `none` requires matching existing audio and still permits artwork transfer. `mirror:true` removes entries absent from the selected source scope, preserving tracks referenced by kept playlists. Reverse the endpoints to sync back; USB uses the same behavior as any other library path.

The applied result's `operation_id` and job's `history_id` identify undo history in the destination. Submit `library.undo` with `{"library":"/Volumes/DJ_USB/Engine Library","id":"<operation_id>"}` to undo there, or `library.history` with the same `library` field to list its operations. The server's configured library remains unchanged. Interrupted operations retain recovery data; undo a pending operation with `force:true` after inspecting it. Do not run Engine DJ during sync application or recovery.

## Saved beat grids

The beat-grid response contains `grid.sampleRate`, `grid.bpm`, and `grid.anchors`. Each anchor has `sample` (sample position, which can be negative for preroll), `beat` (zero-based beat index), and `beatsUntilNext` (the outgoing segment's beat count, `0` on the final anchor). Interpolate the interval between adjacent anchors using `beatsUntilNext`, then divide sample positions by `sampleRate` for seconds. Beats whose index is a multiple of four start bars. The last anchor ends the preceding segment. `bpm` is the whole-grid tempo Engine reports: the beats spanned divided by the grid's duration.

The API reads the adjusted grid Engine plays and edits from `PerformanceData.beatData`; it does not manufacture a grid from a track's BPM. Missing analysis, and grids with fewer than two anchors, return `{"grid":null}`. A saved grid comes with `locked`, `true` when Engine DJ has locked it (`Track.isBeatGridLocked`), so a client can show the lock before it sends an edit that `beatgrid_locked` would refuse. Invalid compressed payloads or inconsistent anchors return `422` with code `invalid_beatgrid`; decoded payloads are limited to 8 MiB. Encoding and decoding use `djtools` v0.2.0's native `BeatData` codec, which writes the full header, both grids, and the trailing source and reference-sample fields.

## Track analysis

`track.analyze` analyzes 1–500 `identifiers` from their audio and writes the selected results: `bpm`, `key`, and `grid` booleans, at least one required. `missing_only:true` keeps a BPM (`bpmAnalyzed` above zero), a key (zero or above), or a usable saved grid a track already has. Writing a new grid also sets the BPM to the grid tempo. Tracks with `isBeatGridLocked` keep their grids. `bpm_range` folds tempos into `58-115`, `68-135`, `78-155`, `88-175` (default), or `98-195`.

With `dry_run:true`, Engine reports the saved values and whether each selected analysis is `planned`, `kept`, `locked`, `excluded`, or `failed`. `replaces_bpm:true` means a planned or excluded grid would set the tempo of a track that already has an analyzed BPM, including in fill-missing mode; `tempo_folded:true` marks tempos that fall outside `bpm_range` or fold by roughly a factor of two. Pass `exclude` as `["<track_id>", "<track_id>#bpm", "<track_id>#key", "<track_id>#grid"]` to leave chosen tracks or analyses out of the plan (excluding `bpm` while writing a grid returns `400 invalid_parameters`). Without `compute:true`, the preview reads the collection without decoding audio, writing results, or creating history. With `compute:true` (preview only), Engine decodes eligible tracks outside exclusive collection access, caches their results under the returned `review_id` for that `bpm_range`, and reports `computed:true` with the real proposed BPM, key, and grid values; follow-up reviews with `review_id` (option or `exclude` changes, or stale re-reviews) and applies reuse those cached results without decoding audio again. While an apply runs, each finished track streams through a `result` event on phase `analyze` and accumulates into the job's `result.tracks`. Submit the returned `plan_token` with the same options, `exclude`, and `review_id` to require the reviewed scope; Engine refuses with `track_analyze_plan_stale` if the saved values or eligible analyses changed.

Audio decodes once through FFmpeg as 22.05 kHz mono. Tempo candidates come from `tactus` and key candidates from `mixedkey`, each over 30-second windows. The beat period and phase are fitted to a spectral-flux onset envelope of the whole track; the bar phase is the one whose beats bring the most spectral change. Windows that agree on a different tempo for at least a minute become tempo-change anchors at the change point between the two fitted grids. Analyzed grids follow Engine's analyzer layout: one anchor a bar before the first downbeat, one per tempo change, and a final anchor at least one second past the end of the audio, written to both the default and adjusted grids so Engine's reset returns to the analysis.

The grid keeps a saved grid's sample rate, because saved cues and loops are positioned with it, and otherwise uses the sample rate Engine recorded in `trackData` or the file's own. BPM analysis stores the whole-grid tempo in `bpmAnalyzed` and its rounded value in `bpm`. Writing a grid stores the same tempo with it, as Engine's analyzer does, so a grid never disagrees with the track's BPM; when `missing_only` would have kept a BPM, the replaced value is reported as written. Key analysis stores Engine's key index in `Track.key` and, when Engine has written `trackData`, in its key field, because Engine reads the key from track data when it loads a track; unreadable track data is left for Engine to rebuild. Analysis never sets `isAnalyzed` or writes overview waveforms, which Engine builds when it loads or analyzes the track. Unselected fields are untouched.

Up to four tracks analyze concurrently. Each track's results are written in its own transaction as soon as they are ready, after rechecking that Engine DJ Desktop is closed; when Desktop starts, the job fails before its next write. One safety snapshot and one undo record cover every track written, including the tracks written before a failure or cancellation; a failed or cancelled job's result still lists the tracks it wrote. Per-track analysis failures are reported in the result rather than failing the job:

```json
{"tracks":[{"track_id":5,"title":"Night Drive","before":{"bpm":122,"key":null,"grid_bpm":null},"bpm":{"status":"written","bpm":124.0065},"key":{"status":"written","key":23},"grid":{"status":"written","bpm":124.0065}},{"track_id":6,"title":"Ambient Intro","before":{"bpm":null,"key":5,"grid_bpm":96},"bpm":{"status":"failed","error":{"code":"no_beat","message":"…"}},"grid":{"status":"locked"}}]}
```

Tracks appear in request order after aliases are deduplicated, with the display title read before analysis: the title, or the filename without its extension. Only selected analyses appear. `status` is `written`, `kept` (`missing_only` found a value), `locked`, or `failed` with an `error` code: `no_beat`, `no_key`, `audio_too_short`, `audio_unavailable`, or `analysis_failed`. Written grids report `tempo_markers` when the analysis found tempo changes. Every track also reports `before`: its analyzed BPM (`bpmAnalyzed` above zero), key index (zero or above) and the saved grid's whole-grid tempo (`grid_bpm`) read before analysis, each `null` when the track had none. A written outcome therefore reads as before and after; a kept or locked one keeps its `before` value.

`track.add` and `staging.import` require native FFprobe to decode an audio frame before moving or installing the source or adding its collection record. A stream declaration alone is insufficient; empty, malformed, unreadable, and non-audio files are refused with `track_not_audio`. Valid silent audio is accepted. An unavailable FFprobe returns `tool_unavailable`; cancellation remains cancellation. Refused staged items retain their source and remain available for review or removal. The admission probe reads the first second relative to the selected audio's initial timestamp, not the entire recording; it does not certify that every later frame is intact.

A `to_playlist` ID that names no playlist refuses `track.add` with `playlist_not_found` before any file is added.

These operations accept `analyze:true` and an optional `bpm_range` to analyze BPM, key, and beat grid of the tracks they add, in the second half of the job's progress. File-tag BPMs are replaced so the stored tempo matches the grid. Analysis failures are reported per track as `analysis` on each added or imported entry and never undo the import; Desktop starting during analysis fails the job, keeping the imports, their undo record, and the result entries for every import.

`intake.import` accepts the same options for one track or a reviewed batch. Omitted or false `analyze` skips analysis. With `analyze:true` the job publishes the `analyze` phase when the import hands over to its analysis, and the receipt carries `analysis` once that analysis finished. If analysis returns an error, including a cancellation it observed, and History finalizes, the job ends `failed` or `cancelled` with code `cancelled`, `engine_desktop_running`, `engine_desktop_unknown` or `analysis_failed`, and retains its receipt and `history_id`. The code is recorded when the analysis ends and the state when the job ends, so a `cancelled` job can carry any of these codes: a cancel that arrives while History is still finalizing an import whose analysis Desktop or a failed write had stopped ends the job `cancelled` with the earlier code. The receipt includes `analysis` for each track whose outcome was written before analysis returned, even if analysis subsequently reported cancellation. If analysis returns successfully and History finalizes, cancellation during finalization leaves the job `succeeded`. Each of these codes on a `failed` or `cancelled` job whose receipt has the job's `history_id` means that History recorded the import as `complete`, so the queue items become `imported` and one Undo reverses the collection changes. A History that did not reach its final record reports its own code instead.

## Beat-grid edits

`POST /v1/tracks/{id}/beatgrid/edits` computes one edit for review without writing the library. It shares the collection read barrier, remains available while Desktop is running, and is available under `/v1/libraries/{key}`. The body is an edit with an optional draft: `anchors` (an adjusted grid from an earlier response) chains edits, and omitting it edits the saved grid. Times are seconds on the track's timeline; `marker` indexes the grid's anchors from 0.

| `edit` | Fields | Effect |
| --- | --- | --- |
| `shift` | `seconds` (nonzero, at most 60 either way) | Moves every beat, including fractional offsets |
| `bar_shift` | `beats` (±1 to ±3) | Moves every downbeat later (positive) or earlier, keeping beat positions |
| `downbeat` | `seconds` | Makes the beat nearest the time start a bar |
| `scale` | `factor` (`2` or `0.5`) | Doubles or halves every segment's tempo from the same anchors; doubling keeps every downbeat and halving every other one. Halving fails with `beatgrid_half_unaligned` when a tempo marker sits between the halved beats |
| `tempo` | `bpm`, `marker?` | Sets the BPM of the segment starting at the marker (default 0); later markers move with the segment's end |
| `marker_add` | `seconds` | Adds a tempo marker on the nearest beat, keeping both tempos |
| `marker_move` | `marker`, `seconds` | Moves an inner marker between its neighbours; both segments keep their beat counts |
| `marker_remove` | `marker` | Joins the segments either side of an inner marker at their average tempo |
| `tap` | `taps` (4–64 increasing times) | Fits the tempo and beat phase to taps. A pause over two seconds restarts the sequence, intervals more than 30% from the median are dropped, and a skipped tap counts two beats. The beat nearest the first tap keeps its index, so bars stay in place |
| `reset` | none | Restores the default grid from the last analysis |

Every result keeps beat indexes consistent and extends or trims the final anchor to the saved sample-length limit. The response is `{"grid":{"sampleRate":44100,"bpm":124.5,"anchors":[…]}}`. Missing analysis returns `409 beatgrid_missing`, and a grid locked in Engine DJ returns `409 beatgrid_locked`; malformed edits return `400 beatgrid_edit_invalid`; tempos outside 30–250 BPM return `422 beatgrid_tempo_range`; a marker on an existing marker returns `422 beatgrid_marker_exists`; inconsistent drafts return `422 beatgrid_invalid`.

`track.grid.update` saves a reviewed draft: `identifier` and `anchors`. It refuses locked grids, validates the grid and requires it to reach the saved sample-length limit, replaces the adjusted grid while keeping the default grid, header, and metadata, and sets `bpm` and `bpmAnalyzed` to the edited grid's whole-grid tempo, as Engine does when editing. Saving is Desktop-protected, snapshotted, and undoable, and returns `{"track_id":5}`. It fails with the edit codes above. Saved cues and loops keep their sample positions.

The matching commands are `engine-cli track analyze <tr|id|path...> [--bpm] [--key] [--grid] [--missing-only] [--bpm-range <range>]`, which analyzes everything when no analysis is chosen, `engine-cli track add --analyze [--bpm-range <range>] <path...>`, and `engine-cli track grid update <tr|id|path>` with exactly one of `--shift`, `--bar-shift`, `--downbeat`, `--double`, `--half`, `--tempo [--marker n]`, `--marker-add`, `--marker-move --marker n`, `--marker-remove`, `--tap t1,t2,…`, or `--reset`, plus `--dry-run` to print the edited grid without saving it.

## Saved cues and loops

`GET /v1/tracks/{id}/performance` is also available under `/v1/libraries/{key}` and accepts the same track identifiers as track details. It shares the collection read barrier and remains available while Desktop is running. It reads `PerformanceData.beatData`, `quickCues`, and `loops` through Engine CLI; it does not write analysis or create an undo record.

The response has `track_id`, an opaque `revision`, and `cues` and `loops` arrays, ordered by native slot (1–8). Unset slots are omitted; an empty name does not mean an unset slot. Colors are `#RRGGBB`. Cue `position` and loop `start`/`end` are source seconds derived from the saved sample rate, preserving fractional precision independently of browser playback speed:

```json
{"track_id":5,"revision":"opaque-current-revision","cues":[{"slot":8,"name":"Outro","color":"#FF0080","position":1.25}],"loops":[{"slot":3,"name":"Break","color":"#0080FF","start":2.5,"end":6.75}]}
```

Missing analysis returns empty marker arrays with the track ID and current revision. Malformed data or a missing sample rate for existing markers returns `422 invalid_saved_performance`; a failed analysis read returns `503 saved_performance_unavailable`. Neither case returns partial markers or guessed timing. Decoding uses `djtools` v0.2.0, including its bounded Qt decompression and native mixed-endian slot codec. The native codec preserves opaque payload fields. Reading does not activate cues or loops or expose the temporary main cue.

The job operation `track.cue.inspect` accepts `identifier` and returns the same saved performance. The collection-writing operations are:

| Operation | Required parameters | Result |
| --- | --- | --- |
| `track.cue.set` | `identifier`, `slot` (1–8), `position` (source seconds), `color` (`#RRGGBB`), `revision`; optional `name` defaults to empty | `{track_id,slot,revision,changed}` |
| `track.cue.clear` | `identifier`, `slot` (1–8), `revision` | `{track_id,slot,revision,changed}` |

Set replaces only the selected slot's position, name, and color. Clear removes only that slot. Both retain unrelated hot cues, loops, beat-grid data, and opaque native payload fields. Names must fit the native 255-byte UTF-8 field. Positions must be finite, nonnegative, and within the native track extent. When beat data is absent, Set uses the rate and extent recorded in native track data or counts decoded first-audio sample frames at that stream's native sample rate. It never derives the extent from container or stream duration metadata, guesses a sample rate, or uses the rounded collection duration. Reading and clearing remain available with offline audio.

The revision binds track origin identity, native performance bytes and row/table presence, and track interpretation inputs. Where audio probing is needed, it also binds the inspected media identity, size, modification time, or explicit unavailable state. Reinspect after replacing or restoring that audio. An incompatible revision fails with `cue_revision_stale`; invalid edits fail with `cue_invalid`; unusable audio fails with `cue_media_unavailable`, and audio changing during preparation fails with `cue_media_changed`. Invalid origin identity fails with `cue_track_identity_invalid`. Set and clear refuse a missing native performance table with `saved_performance_storage_unavailable`, before Desktop protection, snapshots, or history enrollment. This differs from the read failure `503 saved_performance_unavailable`: inspecting absent storage still returns empty markers and a revision. Refreshing or changing access permissions does not supply missing storage; use a library with native performance storage before editing. Malformed saved data uses `invalid_saved_performance` for both reads and edits; check the track in Engine DJ before trying again. These refusals do not create storage or replace native bytes.

Encoding and validation run before the fresh Desktop check, snapshot, and undo history. Apply rechecks the captured state inside its database transaction. Successful writes are Desktop-protected, snapshotted, and undoable; their result comes from the committed edit without a separate post-commit read. A rejected or unreadable job observation must not be treated as permission to repeat an accepted write.

The matching CLI commands are `engine-cli track cue inspect <tr|id|path>`, `track cue set <tr|id|path> --slot A --position 1.25 --name Intro --color '#FF0080' --revision <revision>`, and `track cue clear <tr|id|path> --slot A --revision <revision>`. Slots accept A–H case-insensitively. All three accept `--json`; human inspection includes exact source positions and the revision needed for an edit.

## Stored overview waveforms

`GET /v1/tracks/overviews?ids=4,1,9` returns the overview waveforms Engine DJ stored in `PerformanceData.overviewWaveFormData`, so a track list can draw Engine's own previews without one request per row. It is also available under `/v1/libraries/{key}`. `ids` takes 1–500 comma-separated positive track IDs and may repeat; any other parameter, or an unusable list, fails with `400 invalid_ids`. The read shares the collection read barrier, remains available while Desktop is running, and never builds, repairs, or writes an overview.

```json
{"overviews":[{"id":4,"entries":"CRIb..."},{"id":1,"error_code":"overview_unavailable"},{"id":9,"error_code":"track_not_found"}]}
```

`overviews` follows the requested order, each track once. `entries` is base64 for three bytes an entry (low, mid, and high, 0–255), normally 1024 entries spanning the track, decoded as Engine DJ 5.1.0 reads them: a Qt-compressed stream of two big-endian `int64` counts (the smaller one counts), a big-endian `float64` of samples an entry, the entries, and each band's highest. A track that is not in the library reports `track_not_found`, one Engine has not analyzed `overview_unavailable`, and a damaged stream `invalid_overview`; only an unreadable library fails the whole request. Engine's overview display averages the entries under each pixel column (at most 32), scales the bands by 0.3, 0.4, and 0.625, and stacks them from the bottom. Responses use `Cache-Control: private, no-cache` with a content ETag; a matching `If-None-Match` returns `304`.

## Shared progress fields

The operation produces the same progress events for CLI and HTTP consumers. For CLI NDJSON on stderr, use:

```sh
engine-cli --progress-json track upgrade 42 --clear-timing
```

Command results remain on stdout. Human CLI output displays the same overall percentage.

| Field | Meaning |
| --- | --- |
| `timestamp` | UTC event time in RFC 3339 format |
| `job_id` | Stable identifier for this operation, in CLI and HTTP events |
| `sequence` | Increasing event number within the operation, starting at 1 |
| `type` | `phase_start`, `progress`, `candidate_found`, `candidate_selected`, `smartlist_repair`, `complete`, `error`, or `cancelled`; HTTP adds `queued`, and acquisition can forward other Fetch Track event types such as `metadata_found` and `tagged` |
| `phase` | Stable phase ID: the operation name when it starts, then one of the IDs below. Never interpolated text; names of tools or files go in `subphase` or `message` |
| `subphase` | Optional nested phase; during acquisition, Fetch Track's phase |
| `step`, `total_steps` | Optional stage numbering; Fetch Track's values remain under `source` |
| `percent` | Required overall completion, 0–100; monotonic within an operation |
| `processed`, `total` | Optional item counts for the current phase: `processed` items of `total` finished, including failed items. Present on every item event of a batch phase, `processed` can be 0, and phase starts without items omit both |
| `message` | Optional explanation |
| `source` | Optional upstream event envelope plus `name: "fetch-track"`; retains upstream identity, sequence, timestamp, phase details, percentage, and payloads |
| `candidate` | Optional candidate object forwarded from Fetch Track |
| `metadata` | Optional metadata object forwarded from Fetch Track |
| `result` | Optional result payload; Fetch Track's acquired artifact remains under `source.result` |
| `error` | Optional string for failure or cancellation; HTTP job/status and request errors separately use `{code,message}` |
| `error_code` | Stable code accompanying a string-valued failure; consumers map it to user-friendly guidance |

Stable phase IDs, with the operations that report them. Phases marked with counts carry `processed` and `total` on their item events:

| Phase ID | Operation | Counts |
| --- | --- | --- |
| The operation name, such as `track.add`, `track.rm`, `playlist.track.add`, `playlist.track.rm`, `playlist.track.move`, `track.tags.inspect`, `track.tags.update`, `track.tags.edit`, `track.artwork.embed`, `staging.import`, `track.suggest`, `track.duplicate.inspect`, `library.media.aggregate` | That operation's items: tracks, files, staged items, suggestion batches (`processed` tracks), compared tracks, or media files | Yes |
| `analyze` | `track.analyze`, and `track.add`, `staging.import` and `intake.import` with `analyze:true` | Yes |
| `fingerprint`, `duplicate.compare` | `track.duplicate.scan`, audio duplicate listing | Yes |
| `verify`, `verify.tracks`, `verify.memberships`, `verify.playlists` | `library.verify` | `verify.tracks`, `verify.playlists` |
| `refresh`, `refresh.tracks`, `refresh.scan` | `library.refresh` | `refresh.tracks` |
| `sync.compare`, `sync.backup`, `sync.copy`, `sync.write`, `sync.tracks`, `sync.finalize` | `library.sync` | `sync.copy`, `sync.tracks` |
| `artwork.normalize`, `artwork.tracks`, `artwork.database`, `artwork.database.items`, `artwork.cache`, `artwork.cache.items` | `track.artwork.normalize` | The `*.items` and `artwork.tracks` phases |
| `artwork.prune`, `artwork.prune.database`, `artwork.prune.cache`, `artwork.prune.cache.items` | `library.prune` | `artwork.prune.database`, `artwork.prune.cache.items` |
| `migrate.read`, `migrate.copy`, `migrate.xml` | `migrate.export` | `migrate.copy` |
| `library.discover.locations` | `library.discover` | Yes |
| `tools.dependency.install`, `tools.dependency.update` | `tools.dependencies.install`, `tools.dependencies.update`; `subphase` names the dependency | Yes, one item per tool context |
| `tools.install` | Any request with `auto_install:true` that installs or updates a tool; `subphase` names the tool | No |
| `resolve`, `acquire`, `verify`, `metadata`, `install`, `commit` | `track.upgrade`; `acquire` also for `track.fetch` and `mix.fetch`, with Fetch Track's or Fetch Mix's phase as `subphase` | No |
| `staging.import` | `track.fetch` and `mix.fetch` with `import:true`, after the download | Yes |
| `mix.find`, `mix.download`, `mix.check`, `mix.working`, `mix.waiting`, `mix.import`, `mix.analyze` | Reviewed `mix.fetch`; while preparing a position, `track_index` identifies its tracklist position | No |
| `backup`, `backup.root`, `backup.artwork`, `backup.saved` | `library.backup` | No |
| `restore`, `restore.root`, `restore.artwork` | `library.restore` | No |
| `library.smartlist-repair.apply` | Writes that repair saved Smartlists | No |

During `acquire`, a track fetch's `subphase` is one of Fetch Track's stable phase IDs: `dependencies` (checking its own tools), `search`, `download`, `verify` (checking the downloaded audio), `metadata` (tagging) and `complete`. Map them to labels and treat any other value as generic work; `message` is upstream text and is never a label. A fetch waiting behind a collection write reports the HTTP `queued` event until it starts.

Atomic batch writes (`track.batch.update`, `track.batch.find-replace`, `track.genre.merge`, `track.batch.capitalize`, `track.batch.transform`, custom-tag batches and reviewed imports) apply in one transaction and report no item counts.

Percentages describe completed stages or items, not elapsed time. A phase may remain at the same percentage while it works. Only successful completion emits 100%; errors and cancellations retain the last percentage.

During upgrade, Fetch Track's overall 0–100% maps to Engine's acquisition interval of 15–70%. For example, source 50% becomes Engine 42.5%. `source.percent` retains 50. Verification, metadata preservation, installation, and database work follow acquisition. Fetch Track's terminal event remains an Engine progress event until Engine finishes its own work. Engine's job identity and sequence are independent of Fetch Track's, which remain under `source`.

## Consume SSE

Every SSE frame uses `event: progress`; read `data.type` to distinguish event types. Its `id` is the job's sequence number. Browser clients can use native `EventSource`:

```js
const events = new EventSource(`${baseURL}/v1/jobs/${jobID}/events`);
events.addEventListener("progress", async ({ data }) => {
  const event = JSON.parse(data);
  console.log(event.percent, event.phase);
  if (["complete", "error", "cancelled"].includes(event.type)) {
    events.close();
    const job = await fetch(`${baseURL}/v1/jobs/${jobID}`).then(r => r.json());
    console.log(job);
  }
});
```

Reconnect with the `Last-Event-ID` header to replay events after that sequence. Browsers send this header automatically on reconnect. A consumed terminal cursor returns `204`, stopping reconnection. An expired cursor returns `409`; retrieve status and reconnect without a cursor. Heartbeat comments arrive every 15 seconds while idle.

Job status includes `created_at` (UTC RFC 3339 with fractional seconds), optional `started_at` after scheduler admission, and optional `finished_at` together with its final state. Queued cancellation has no `started_at`. These timestamps remain fixed when observing progress or polling status.

`parameters` contains only supplied fields admitted by the operation catalog, preserving explicit false, zero, null and empty values without inventing defaults. `parameters_omitted`, when present, names withheld top-level fields. Capability tokens, credential-related fields (including nested keys), and fields containing URLs with user information, query strings or fragments are withheld entirely. Filtering affects observations only; the operation executes its original validated inputs. The same details appear in submission, status and cancellation responses.

The server retains up to 128 jobs and 1,024 events per job in memory. When it needs a slot it evicts the oldest finished dry run first, then the oldest finished job, so previews never push finished writes out of retention; it rejects submissions with `503` when all slots are active. Restarting clears job status and events. Durable library undo history is separate. An evicted or unknown job returns `404`.

## Library-local custom tags

Custom tags are separate from embedded audio-file tags. Existing
`track.tags.inspect` and `track.tags.update` retain their file-metadata meaning.
The following operations use the selected library endpoint and the ordinary job
submission/result envelope. Category and value IDs are opaque UUID strings.

| Operation | Parameters | Result |
| --- | --- | --- |
| `tag.category.list` | None | `{revision,unavailable_tracks,categories:[{id,name,mode,conflict_tracks?,values:[{id,name,track_count}]}]}` |
| `tag.category.create` | `name`, `revision` | `{id,revision,changed}` |
| `tag.category.update` | `id`, `name`, `revision` | `{id,revision,changed}` |
| `tag.value.create` | `category`, `name`, `revision` | `{id,revision,changed}` |
| `tag.value.update` | `id`, `name`, `revision` | `{id,revision,changed}` |
| `tag.category.move`, `tag.value.move` | `id`, `revision`, optional `before` | `{id,revision,changed}` |
| `tag.category.mode` | `id`, `mode` (`multiple` or `single`), `revision` | `{id,revision,changed}` |
| `tag.category.delete`, `tag.value.delete` | `id`, `revision`, `dry_run`, optional `plan_token` | `{id,revision,plan_token,affected_tracks,removed_assignments,removed_values,applied}` |
| `tag.value.merge` | `id`, `into`, `revision`, `dry_run`, optional `plan_token` | `{id,into,revision,plan_token,affected_tracks,moved_assignments,applied}` |
| `track.custom-tags.list` | None | `{revision,unavailable_tracks,categories:[{id,name,mode,values:[{id,name,track_count}]}],tracks:[{track_id,values:[value_id...]}]}` |
| `track.custom-tags.inspect` | `track` | `{track_id,revision,values:[value_id...]}` |
| `track.custom-tags.update` | `track`, `revision`, `values` | `{track_id,revision,values:[value_id...]}` |
| `track.custom-tags.batch-inspect` | `tracks` | `{revision,track_ids,categories:[{id,name,values:[{id,name,selected_tracks}]}]}` |
| `track.custom-tags.batch-update` | `tracks`, `revision`, `add`, `remove`, `dry_run`, optional `plan_token`, `with_track_changes` | `{revision,track_ids,add,remove,replaced,plan_token,changed_tracks,added_assignments,removed_assignments,applied,track_changes?}` |
| `tag.reconcile` | `revision`, `dry_run`, optional `plan_token` | `{revision,plan_token,unavailable_tracks,removed_assignments,applied}` |
| `tag.playlist.list` | None | `{revision,playlists:[{id,playlist_id,name,query,track_count}]}` |
| `tag.playlist.create` | `name`, `query`, optional `revision`, `dry_run` | `{id?,playlist_id?,folder_id?,name,unique_name,query,matched_tracks,revision,applied}` |
| `tag.playlist.delete` | `id`, optional `keep_playlist` | `{id,playlist_id}` |
| `tag.playlist.reconcile` | optional `id` | `{playlists:[{id,playlist_id,name,added,removed,track_count,missing?}],updated}` |

Set `with_track_changes` to include `track_changes` in the preview and apply
result. Its `changed_track_ids` identify the tracks whose assignments change.
Its opaque `effect_token` binds the exact resolved tracks, native origins and
assignment changes independent of the companion revision. After a separate
batch succeeds, a client can preview the next selection against the revision
returned by that write and compare its effect token with the reviewed effect.
Apply always requires the current revision and the new `plan_token`.

`track.custom-tags.list` reads one library-wide taxonomy and assignment snapshot under
the collection read barrier. Both parts share the same companion revision. The
`tracks` array resolves native origin identities to current library-local track
IDs, ordered by ascending track ID; each value ID array is sorted. Tracks without
assignments and origins absent from this library are omitted from `tracks`; the
latter remain counted in `unavailable_tracks`. The complete current collection is
returned without truncation, so response size follows its assigned-track and
value counts. The read neither creates companion storage nor prunes assignments,
and does not create a snapshot or undo record.

`track` uses the existing single-track selector syntax. `values` is the complete
replacement array of value UUID strings; an explicit empty array clears the
track's custom tags. Missing or null arrays are rejected. Duplicate IDs and IDs
not present in this library are rejected. Assigning several values from the same
category is supported. Response arrays are arrays even when empty.

Batch inspection and updates accept 1–500 track selectors in `tracks`. Repeated
selectors resolving to the same local track are deduplicated in first-seen order;
`track_ids` returns that exact resolved order. Inspection counts each value's
assignments among these selected current tracks in `selected_tracks`, including
zero counts. It never changes assignments.

For batch updates, `add` and `remove` are required arrays of value UUIDs. Explicit
empty arrays preserve existing assignments. Values absent from both arrays are
kept; the operation does not replace each track's entire assignment set. Duplicate
IDs, unknown IDs, and IDs present in both arrays are rejected. Preview with
`dry_run:true`, then apply the same selection, revision, actions, and returned
`plan_token` with `dry_run:false`. The token binds the deduplicated local IDs,
their native origins, the global revision, and exact Add/Remove actions. Changes
to those identities or assignments require a new review.

`changed_tracks` counts selected local tracks whose assignments change.
`added_assignments` and `removed_assignments` count distinct native-origin/value
pairs. Apply commits the whole batch atomically and creates one undo history
entry. A preview with zero changed tracks succeeds; applying that reviewed no-op
is rejected with `tag_no_changes` before Desktop checks, backup, or history.
It does not change the operation's collection-write effect or scheduling.

The opaque `revision` covers both taxonomy definitions and all track assignments.
Read it from the latest list or inspect result and submit it unchanged with every
write. A concurrent definition or assignment change rejects a stale write with
`tag_revision_stale`; refresh both taxonomy and the selected track before editing
again. An unchanged replacement succeeds without modifying the store.

Assignments use Engine's native origin UUID and origin track ID, not paths or
local row IDs. `track_count` counts distinct assigned origins still present in
the selected Engine library. `unavailable_tracks` counts distinct assigned
origins no longer present after external edits, separately from current track
counts. Neither derived count changes the stored revision. List, inspect, and
preview never remove assignments or create a companion database.

To remove unavailable-track assignments, review `tag.reconcile` with
`dry_run:true`, then submit the same revision and returned plan token with
`dry_run:false`. The token binds the exact missing origins as well as companion
content; external origin restoration invalidates it even if companion bytes did
not change. Successful apply retains the reviewed counts and token, returns the
resulting revision and `applied:true`, and is undoable. Existing unavailable
assignments survive unrelated edits. Normal collection mutations remove only
assignments whose origins that mutation removed; duplicate merge unions values
onto the surviving native origin within the same history boundary. Sync rejects
unavailable assignments with `tag_assignments_stale` until reconciliation has
been reviewed and applied. No origin is inferred from matching filenames.

Deletion requires review. Submit `dry_run:true` to obtain counts and a plan token.
Submit the same ID, revision, and token with `dry_run:false` to apply. The token is
bound to the deletion kind, identity, and complete revision. Applying a category
deletion removes its values and their assignments; applying a value deletion
removes that value's assignments. `affected_tracks` counts distinct assigned
origins currently present in Engine; `removed_assignments` counts all stored
track/value pairs, including unavailable origins. `removed_values` counts value
definitions. The token also binds the exact currently affected origins, so an
external removal or restoration requires a fresh review even when the companion
revision is unchanged. Preview returns the current revision and `applied:false`; successful
application returns the new revision and `applied:true`. Changed impact requires
a new preview rather than accepting a stale consent.

Names are trimmed using Unicode whitespace and normalized to NFC. They must
contain 1–100 Unicode code points, valid UTF-8, and no control characters.
Unicode case-folded names must be unique across categories in the library, or
across values within the same category. The normalized display spelling is
retained. Renaming a value does not move it to another category.

Categories list in their saved order, and each category's values in theirs; new
ones go last. A move places the category among the categories, or the value among
its own category's values, before the sibling `before` names, or last without it.
Moving before itself or before an ID outside those siblings reports
`tag_move_invalid`.

A category's `mode` is `multiple`, letting a track hold any of its values, or
`single`, holding at most one per track, as an Energy scale does. Adding a
single-choice value in a batch update takes the place of the track's other value
in that category; `replaced` lists those other values, and the plan removes them.
Assigning two values of one single-choice category reports `tag_single_conflict`.
Switching a category to `single` while any track holds two of its values reports
`tag_mode_conflict`; another mode reports `tag_mode_invalid`.

`tag.value.merge` folds the value `id` into `into`, another value of the same
category: every track holding `id` holds `into`, every tag playlist query
naming `id` names `into`, and `id` is deleted. A dry run
counts the present tracks holding `id` (`affected_tracks`) and those of them that
do not already hold `into` (`moved_assignments`), and returns a plan token bound
to the values, the revision and those tracks; applying requires it
(`tag_plan_stale` otherwise). Values in different categories, or a value merged
into itself, report `tag_merge_invalid`.

`tag.playlist.create` creates an ordinary Engine playlist under the top-level
`Tags` folder backed by a saved tag, color, and rating query (`tags_any`,
`tags_all`, `tags_none`, `untagged`, `colors`, `rating_min`, `rating_max`,
`missing`). Name collisions under `Tags` resolve automatically to `Name (2)`,
`Name (3)`, and so on. `dry_run: true` runs as a collection read and returns the
resolved name and current match count. Tag, color, and rating writes reconcile
tag playlists inside the same protected snapshot and undo entry; `tag.playlist.reconcile`
also reconciles on demand. `playlist.tree` annotates managed playlists with
`tagPlaylistId`, and manual membership edits (`playlist.track.add`,
`playlist.track.rm`, `playlist.track.move`, `playlist.reorder`) refuse managed
playlists with `tag_playlist_read_only`.

List, inspect, batch inspection, batch previews, deletion previews, and reconciliation previews are reads. Actual writes use the collection
write barrier, fresh Desktop protection, snapshot, and durable history contracts.
Validation errors include `tag_name_invalid`, `tag_name_exists`,
`tag_values_required`, `tag_value_duplicate`, `tag_not_found`,
`tag_track_identity_invalid`, `tag_revision_stale`, `tag_plan_stale`,
`tag_tracks_invalid`, `tag_actions_overlap`, `tag_no_changes`,
`tag_move_invalid`, `tag_mode_invalid`, `tag_mode_conflict`,
`tag_single_conflict`, `tag_merge_invalid`, `tag_playlist_query_empty`,
`tag_playlist_query_invalid`, `tag_playlist_not_found`, and
`tag_playlist_read_only`.
`track_not_found` retains its existing meaning. Clients must display their safe
error-code catalog messages rather than raw diagnostic text.

Unreadable or unsupported companion storage reports `tag_store_unavailable`.
Sync previews report `sync_tag_name_conflict` for distinct taxonomy IDs with
colliding normalized names and `sync_tag_reference_conflict` for accepted
decisions that would leave retained values or assignments without definitions.
Those conflicts must be resolved in the source/destination taxonomy or plan;
an automatic name-based identity merge is not performed. Partial multi-file
publication reports `history_recovery_required`, retains the pending history ID,
and refuses further collection writes until explicit forced undo recovery.

## Library-local track colors

Track colors are independent Engine CLI companion state, stored in
`.engine-cli/colors.db`. They are neither embedded audio tags, custom-tag values,
nor native Engine DJ Desktop colors. Each native origin UUID/track-ID pair has
at most one color. No identity is inferred from a path, filename, or another
library's local row ID.

| Operation | Parameters | Result |
| --- | --- | --- |
| `track.color.list` | None | `{revision,unavailable_tracks,tracks:[{track_id,color}]}` |
| `track.color.inspect` | `track` | `{track_id,color,revision,changed}` |
| `track.color.update` | `track`, `revision`, `color` | `{track_id,color,revision,changed}` |
| `track.color.batch-update` | `tracks`, `revision`, `color`, `dry_run`, optional `plan_token` | `{revision,track_ids,color,plan_token,changed_tracks,cleared_tracks,tracks:[{track_id,before,after}],applied}` |
| `track.color.reconcile` | `revision`, `dry_run`, optional `plan_token` | `{revision,plan_token,unavailable_tracks,removed_assignments,applied}` |

These operations use the selected library endpoint and ordinary job envelope.
`track` accepts the existing single-track selector syntax. A color is exactly
`#RRGGBB`, accepted case-insensitively and returned uppercase. An explicit empty
string clears a color; missing, null, whitespace, and other formats are rejected.
An unassigned track returns `color:""`. The opaque revision covers all stored
assignments, including unavailable origins, and must match on every write.

List returns every assigned current track in ascending local-ID order under one
collection read barrier and revision. It omits unassigned tracks and separately
counts unavailable assigned origins. List and inspect do not create storage,
remove assignments, or create backup/history records. Update requires fresh
Desktop protection and creates one undoable collection change. An unchanged
update is rejected with `color_no_changes` before backup or history enrollment.

`track.color.batch-update` sets one color on 1–500 selected tracks, or clears
theirs with `color:""`. Selectors resolve in order and duplicates collapse to
their first occurrence. A dry run lists each selected track's color before and
after, counts the tracks it changes and clears, and returns a plan token that
binds the resolved native identities, the stored revision and the color.
Applying requires the same tracks, revision, color and that token; any other
token, or a selection that resolves differently, is refused with
`color_plan_stale`, and a plan that changes nothing with `color_no_changes`.
The write is Desktop-protected and one undoable collection change; a dry run is
a read. An empty or oversized selection reports `color_tracks_invalid`.

Colors for externally removed tracks remain recoverable until explicit consent.
Review reconciliation with `dry_run:true`, then apply the same revision and exact
returned plan token. The token binds the missing identities, not only their
count; restoring or replacing an origin requires a new review. Apply returns
the reviewed counts/token, resulting revision, and `applied:true`. Zero-removal
application is rejected with `color_no_changes`. Reads and previews never prune
or enroll storage. Normal collection removal prunes only origins removed by
that operation, and Undo restores their colors.

Duplicate inspection includes each candidate's color. An assigned survivor
keeps its color; an unassigned survivor inherits a single distinct color from
removed tracks. Distinct removed colors with no survivor color are refused
before safety enrollment with `color_merge_conflict` so a choice can be made
before destructive merging.

Version-three backup presence metadata records tags, source archives, and colors independently. A snapshot whose
presence metadata records no colors restores absence rather than retaining later
colors. Version-one and version-two presence metadata predate colors and likewise restore their
absence; older backups without any companion section likewise restore absence.
Undo preserves the state it replaces. Library move/delete and ordinary history
include enrolled companion files. Sync plans scope colors to selected tracks,
bind both libraries' stored color revisions, and use the existing source versus
destination conflict decisions. Audio reuse binds the accepted color to the
surviving destination origin. Unavailable assignments reject sync with
`color_assignments_stale` until reviewed reconciliation. Engine and companion
publications are not one SQLite transaction: a failed companion publication
after Engine changes retains pending history and reports
`history_recovery_required` for explicit forced Undo recovery.

Validation and recovery codes are `color_invalid`, `color_revision_stale`,
`color_track_identity_invalid`, `color_tracks_invalid`, `color_plan_stale`, `color_no_changes`,
`color_store_unavailable`, `color_merge_conflict`, and `color_assignments_stale`.
`track_not_found` retains its existing meaning. Render safe catalog guidance
rather than raw diagnostics.

The corresponding commands are `track color list`, `track color inspect <track>`,
`track color update <track> --revision <revision> --color <#RRGGBB>`, and
`track color batch-update --tracks <track...> --revision <revision> --color <#RRGGBB> --dry-run`
and `track color reconcile --revision <revision> --dry-run`, each followed by the same
options and `--plan-token <token>` to apply. Use `--color=` for explicit clearing.

## Library health checks

`library.verify` audits the selected library through the collection read barrier. A completed report retains the existing health counters and `isHealthy` field. Playlist memberships resolve through both their origin database UUID and track ID; a local track row ID alone does not identify a saved membership.

The audit opens each track's audio at the path audio streaming uses: a relative stored path is joined to the library directory, and an absolute stored path is used as stored. A track whose audio cannot be opened has exactly one of these issues in `issues[].type`, and `GET tracks/{id}/audio` answers 404 `audio_unavailable` for it when its file type can be played in a browser:

| `type` | Counter | Meaning |
| --- | --- | --- |
| `missing_on_disk` | `missingOnDiskCount` | No file exists at the path. |
| `volume_not_mounted` | `volumeNotMountedCount` | The file is absent and so is the folder or drive that a volume with this path would be mounted at. The audit infers this from the path, and has no other evidence of the volume. |
| `audio_unreadable` | `audioUnreadableCount` | The path cannot be opened as a file for another reason, such as denied access or a folder at the path. |

`missingOnDiskCount` counts only `missing_on_disk`. All three make `isHealthy` false. A volume counts as not mounted when the folder or drive the system gives it is absent: `/Volumes/<name>` on macOS; `/run/media/<user>/<name>`, `/media/<user>/<name>` or `/media/<name>` on Linux; the drive or network share on Windows. Anywhere else, including `/mnt`, or when that folder is still present, an unmounted volume cannot be told from a deleted folder and its files are `missing_on_disk`. A track without a stored path, such as a streaming track, has no file to check. Verification classifies audio only by opening the resolved path and leaves the stored `isAvailable` flag unchanged.

An unreadable collection table, unreadable membership row, or invalid saved playlist chain fails the job with `error.code: "library_verify_incomplete"` and no result. An incomplete audit never returns a partial healthy or unhealthy report. Cancellation and timeout retain their existing classifications. Retry the check; if the failure persists, inspect the library in Engine DJ before making changes. Verification performs no repair and creates no snapshot or Undo entry.

## Operations

### Incoming local-file queue

The `intake.*` jobs use the selected library endpoint and server-local source paths. The durable queue lives in `<lib-dir>/.engine-cli/intake.db`. Opening an API library resumes preparation; closing the library or API cancels and joins its worker before closing storage. Preparation copies files into staging and preserves the originals. Source identity, size and modification time are checked around copying; a quiet interval is a readiness heuristic, not a promise that another application has finished writing. Preparation never imports into the collection.

| Operation | Parameters | Result |
| --- | --- | --- |
| `intake.list` | none | queue view |
| `intake.process` | none | queue view after preparation reaches no eligible work |
| `intake.enqueue` | required `paths: string[]` | items in request order |
| `intake.cancel`, `intake.retry` | required positive integer `id` or `ids: int[]` (1–500); `intake.retry` also accepts `reprepare: true` for staged items whose staged copy changed | updated item or `{items}` |
| `intake.pause`, `intake.resume` | none | durable control state |
| `intake.import.review` | positive integer `id`, ordered `ids` (1–500), or mixed `items` (`{id?, staging_id?, decision?: "import"|"leave", to_playlist?, new_playlist?, tags?: {title?, artist?, album?, genre?, year?}}`, 1–500); optional `to_playlist` selector or batch-only `new_playlist` name | staged import review (including per-item `matches` and non-fatal `status: "failed"` + `error_code` entries) |
| `intake.import` | same selection and destination as review; required `plan_token`; optional `analyze` and `bpm_range` as described under track analysis | `{item_id,history_id,track_id}` for `id`, `{history_id,items:[{item_id,history_id,track_id}]}` for `ids`, or `{history_id,imported:[{id,intake_id?,track_id,analysis?}],left:[staging_id]}` for `items` |

List and import review are read operations. Enqueue, process, cancel, retry, pause and resume have `system` effects and create no collection snapshot or Undo entry. Import has a `collection` effect with fresh Desktop protection, automatic backup unless disabled, and ordinary collection History/Undo. Inspect the live operation catalog for parameter metadata.

`GET /v1/intake` returns the queue view without creating a job, so clients polling the queue do not evict finished jobs from the bounded job store. The queue view contains `items`, `control:{paused,reason?}`, and optional safe `worker_error_code` and `recovery_error_code`. Items contain `id`, `source_path`, `source_size`, `source_modified` (Unix nanoseconds), `status`, `attempt` and `cancel_requested`; `stage_id`, `content_hash`, `error_code` and `history_id` appear when available. Queue IDs are distinct from collection track IDs and opaque staging IDs. Status is `queued`, `preparing`, `staged`, `failed`, `importing`, `imported` or `cancelled`. Listing waits for initial receipt reconciliation, not completion of preparation. Empty storage returns an empty item array. A queue reopen failure after a committed library replacement is exposed separately as `recovery_error_code`; it does not reverse that replacement.

Enqueue preserves FIFO insertion order and deduplicates the same observed source version, including versions with retained import receipts. Earlier items remain durable if a later path fails. Processing waits for reconciliation and eligible preparation; item failures remain on the items, so a completed process job is not proof that every item staged successfully. Cancellation preserves sources and does not undo a committed import. Retry refuses History-owned import versions; a prepared copy returns to staged, otherwise it returns to queued.

Pause stops preparation and explicit imports. Control reasons are `manual`, `restored` or `history_unavailable`; an active queue omits the reason. Library replacement stops and joins the local worker before replacing storage. Backup/restore includes the queue, but restored queues remain paused until explicit resume. Missing or incomplete History evidence retains a recovery condition rather than authorizing a duplicate import. A live History publisher instead causes a cancellable wait, not a worker failure. The operational queue and its import receipts are excluded from ordinary collection snapshots, so Undo cannot reset deduplication or make a committed version eligible again.

Use the reviewed import sequence:

1. Enqueue sources and inspect or process the queue until all chosen items are staged.
2. Submit `intake.import.review` with the queue item selection. Omit a destination for the collection alone, supply an existing playlist selector, or use `ids` and supply a new top-level playlist name. Review returns `items` (staging `id`, `title`, `status`, optional `destination` and `content_hash`), `to_playlist` or `new_playlist` when applicable, `ready`, `skipped` and `plan_token`.
3. Inspect the destination and submit `intake.import` with the exact token, same queue IDs in the same order, and identical destination. Changed staged bytes or destination state require a fresh review.
4. Monitor the job and refresh the queue. Retain a nonempty result and `history_id` even when the job fails or is cancelled, during analysis or cleanup: such a job does not prove that the collection remained unchanged. Offer the retained Undo/recovery information instead of submitting the import again. After a stopped analysis the import is finished. Analyze those collection tracks with `track.analyze`. Pending-History recovery applies only when the import's History did not reach a durable final record.

A batch publishes its queue intents together before installing the staged audio, adds its tracks and playlist membership in one collection transaction, then publishes its ordered receipts together before the History After snapshot. If the collection transaction rolls back, the new playlist and tracks are absent and the original queue selection remains staged. Every item receipt shares one History ID, including when the transaction creates a destination playlist. Undo reverses the batch under that one entry. A legacy single-item import retains its original receipt shape. Restart reconciliation resolves interrupted post-commit results without repeating collection import. Undo changes the effective item state to cancelled; Undo-of-Undo restores imported status. Both retain the receipt and source-version deduplication. Prepared staging evidence remains retained for recovery.

Retained-receipt reconciliation observes retained import receipts under the existing History owner, then the intake worker owner, matching import ownership order. It rereads the current ImportIntent tuple (item_id, history_id and persisted track_id receipt) and conditionally updates all matching item states in one queue transaction while both are held; Resume retains that boundary until successful reconciliation clears suspension. An empty intent set does not create or wait on History merely to prepare sources. Missing History is checked again under the worker owner before pausing recovery. Closing the service cancels an initial History wait and joins it without publishing initial readiness or treating cancellation as a worker failure. These semantics do not combine the independent publications into one transaction.

Collection reads and import review wait cancellably for an existing History publisher or receipt-reconciliation observer through the shared Smartlist-safe read boundary. Overlapping readers share the library's native observation lease; a reader waiting in one library does not block reads or lease releases in another. A pending Smartlist repair still refuses observation immediately. History listing and publication retain their fail-fast ownership policy. This read boundary does not recover or apply repair, create a snapshot or Undo entry, or change import application ownership.

History coordination uses its dedicated empty `lock.db`: readers open an existing file read-only and hold a native shared transaction; publishers and receipt-reconciliation observers hold an exclusive transaction. This file is never initialized as a data database. A nonempty or nonregular lock file is refused before opening it. Reading a library without enrolled History does not create that file; concurrent first-time enrollment causes the observation to retry under the native lease.

A staged copy belongs to its queue item. Prepared copies keep their source filename, stay out of `GET /v1/staging` and `staging.list`, and `staging.import` and `staging.rm` refuse them with `staging_queue_owned`, so the queue's receipts remain the only import path. Review refuses a prepared file without readable audio with `track_not_audio`.

Render stable codes through the client's safe message catalog. `intake_replacing` means a competing library replacement owner must finish. `intake_paused` requires inspecting control state and explicit resume. `intake_selection_invalid` requires a valid ordered selection and at most one destination. `intake_import_recovery_required` and `intake_recovery_required` require retained History/storage recovery. `intake_source_changed`, `intake_staged_changed` and `intake_state_changed` refuse stale observations (`intake.retry` with `reprepare: true` resets a changed staged copy back to `queued`). `fetch_fingerprint_rejected` reports a downloaded candidate whose audio fingerprint did not match the requested track. Worker and recovery codes describe confirmed failures; pending refreshes do not establish a new failure. The CLI equivalents and flags are documented in the [incoming-file command reference](../skills/engine-cli/references/intake.md).

### Watched local folders

Poll `GET /v1/intake/watch` for the selected library's watch state. Its library-scoped form is `GET /v1/libraries/{library}/intake/watch`. These synchronous reads create no jobs, so polling preserves retained job results. The `intake.watch.list` operation returns the same state for command clients.

The selected library owns durable watch configuration in `.engine-cli/watch.db`. Watch operations use server-local paths and stage eligible sources through the incoming-file queue; they never import into the collection. An open library owns discovery, and closing or replacing it cancels and joins discovery before storage closes. A standalone CLI invocation joins its service before exiting.

| Operation | Parameters | Result |
| --- | --- | --- |
| `intake.watch.list` | none | watch state |
| `intake.watch.add` | required `path: string`, `revision: int64`; optional `recursive: bool` (default `true`) | updated watch state |
| `intake.watch.enable`, `intake.watch.disable`, `intake.watch.remove` | required opaque `id: string`, `revision: int64` | updated watch state |
| `intake.watch.activate` | required `revision: int64` | updated watch state |
| `intake.watch.reconcile` | none | watch scan |

List has a `read` effect and does not enroll absent storage. All other watch operations have `system` effects without collection snapshots, collection Undo entries or Desktop write checks. Configuration changes require the exact listed revision; `watch_revision_changed` requires a fresh list before another change. Explicit `recursive:false` restricts discovery to immediate children.

Watch state contains `revision`, `suspended`, required `reason` (`""` or `"restored"`), `manager` (`inactive`, `starting`, `running` or `degraded`), optional safe `error_code`, and ordered `roots`. Each root contains opaque `id`, canonical `path`, `recursive`, `enabled`, `phase`, nullable `last_scan_at`, `observed`, `pending`, `linked` and optional safe `error_code`. A watch scan contains `completed`, `roots`, `observed`, `queued`, `associated`, `pending` and resulting `state`. `queued` reports new queue insertions; association with an existing queue version does not claim that discovery created it. Scan completion does not imply every pending observation is ready for staging.

A configured root alias resolves once at enrollment and retains the canonical path and native directory identity. Replacing that directory requires new authorization; discovery never silently repins it. Descendant symbolic links and library/operational storage are excluded. Overlapping enabled roots remain independently authorized and share source-version deduplication. Disabling or removing one root preserves queued items and retained handoff evidence.

Filesystem notifications are discovery hints. Full scans and fresh source identity/size/modification observations reconcile changes, and quiet time remains a readiness heuristic. Queue pause suppresses automatic enqueue as well as preparation. Restored watch configuration remains suspended until explicit `intake.watch.activate`; activating watch configuration and resuming the queue are separate actions. Neither action bypasses the reviewed, protected collection import sequence.

### Staged music

Staged acquisitions live under `<lib-dir>/.engine-cli/staging/`, independently of collection rows. Each item has a stable opaque `id`, `kind` (`track` or `mix`), `title`, `status` (`pending`, `ready`, or `failed`), and UTC `created_at`. Optional fields include `artist`, `album`, `source_url`, `query`, `error`, `audio_path`, `artwork_path`, `parent_id`, and `index`. Paths are relative to staging storage so moving the library preserves acquisitions. A track's `parent_id` identifies its mix; `index` preserves mix order. Failed or missing acquisitions remain available for retry after restarting the server. A failed `track.fetch`, `mix.fetch`, or `staging.retry` whose changes stay inside its own staged items records no undo history, and its job has no `history_id`; discard the failed item with `staging.rm` instead. A failure that changed the collection or files outside those items keeps its undo record.

`GET /v1/staging` and the `staging.list` job return a flat array, including mix groups and their child tracks; empty storage returns `[]`. Copies owned by the incoming queue are omitted. `staging.inspect` accepts `{"id":"..."}` and returns one item, with an additional `items` array for a mix's children. `staging.duplicates` accepts the same parameters and returns collection candidates using the existing case-insensitive, trimmed title-and-artist metadata matcher. These candidates are evidence for review, not proof of identical audio.

`GET /v1/staging/{id}/audio` and `/artwork` stream the staged item's media, with normal origin checks and HTTP byte ranges. Media paths cannot be supplied by clients; paths and symlinks are confined to staging storage. Missing items or media return `404`; unsupported media types return `415`.

`staging.import` accepts `{"ids":["..."],"to_playlist":"optional existing playlist ID"}`, plus `analyze` and `bpm_range` to analyze the imported tracks as described under track analysis. Individual track IDs select tracks; a mix ID selects all its child tracks. Repeated selections are deduplicated. The result contains `imported` (`{id,track_id}` entries pairing each staged ID with its collection track) and `failed` (`{id,error}` entries), always arrays. Failed/pending children remain staged. Each ready track is installed under `Music/staging/<id>/`, imported through the ordinary Engine track operation, and optionally assigned to the playlist before its staged item is removed. Failed imports retain their acquisition for retry. If collection import succeeds but staged cleanup fails, the same ID appears in both arrays with a `track imported but staged cleanup failed` error; the acquisition stays staged for retry, which reuses the existing collection track. Completed mix groups disappear only after all children have been imported. Partial success is represented by both arrays; inspect `failed` even when the job succeeds.

`staging.rm` accepts `{"ids":["..."]}` and returns `{"removed":["..."]}`. Selecting a mix removes its children too. Removal records the actual manifests and media in undo history and leaves collection rows untouched. Import requires the ordinary fresh desktop check and safety snapshot. Undoing import restores staged acquisitions and reverses installed files, collection records, and playlist changes. Stage-only removal does not require a desktop check or collection snapshot.

The CLI equivalents are `engine-cli staging list [--json]`, `staging inspect <id> [--json]`, `staging rm <ids...> [--json]`, and `staging import <ids...> [--to-playlist <id>] [--json]`.

The operation catalog includes `effect`: `read`, `staging`, `collection`, `filesystem`, or `system`. `mutates` identifies an operation whose base effect changes state; `effect` distinguishes its scope. Collection effects receive desktop protection, safety snapshots, and database snapshots in their undo history (`scope: "collection"` in `library.history` entries). Staging and filesystem effects never write Engine databases: their undo history (`scope: "files"`) preserves only the files they change and copies no database. Entries recorded before scopes existed list as `collection`. A fetch request that also imports is treated as a collection effect when executed. Before `track.fetch` imports, Engine checks the finished download against the collection: when a track has the same artist and title, versions in parentheses aside, and a length within 2 seconds of the decoded download, the import is withheld and the result is `{acquisition, import_withheld: {reason: "in_collection", matches}}`, with `matches` in the shape `track.candidates` reports. The download stays in Staging, and because no database changed, its history entry has `scope: "files"`, so its undo removes only the download and its staged item. Another edit of the title, with another length, imports as usual. `if_owned` sets this: `stage` (the default) holds the download, `import` imports it anyway. `parameter_effects:{"auto_install":"system"}` identifies the additional tool-install effect when that parameter is true, including read operations and dry runs. `staging.retry` reports `additional_effects:["system"]` because saved acquisition options may install missing tools. These additional effects do not replace collection or staging protection.

`track.fetch` and `mix.fetch` accept `analyze: true` only with `import: true`. After importing, Engine writes BPM, musical key and beat grid for the added tracks under the same undo record. An optional `bpm_range` sets the analysis range. Each imported entry may include an `analysis` report with per-field results. Downloads kept in Staging are unchanged by analysis.

`mix.inspect` previews a tracklist without writing collection files or undo history. `track.candidates` and `mix.candidates` are reads: they record no undo history and return no `history_id`. Each keeps its selection token as acquisition state under `.engine-cli/acquisition-selections/` for 24 hours, and at most the newest 200 tokens are kept. These three lookup operations accept query and acquisition options. Import and playlist assignment belong to fetch operations.

`mix.inspect` with `with_plan: true` returns normalized `tracks` with `index`, `artist`, `title`, optional `timestamp` and `duration`, `unidentified`, and collection `matches` classified as `exact` or `possible`. An exact match requires matching artist and title with a known, matching duration. The response includes `source` (`title`, plus `url` and `site` when known) and a library-scoped `plan_token` kept under the same retention rules as candidate selections. The preview creates no staged items or undo history. To preview an alternative source, send both `candidate_url` and `selection_token` from `mix.candidates` with the same query and options. Plan previews require `auto_install: false` or omission, and return `mix_tracklist_unavailable` when extraction yields no tracklist.

`mix.fetch` with a `plan_token` and `tracks` (reviewed tracklist positions) downloads only those tracks. Engine keeps them in source order and reuses the reviewed options. Unknown, unidentified and repeated positions fail before a download starts. The result includes the staged mix `item` and ordered `tracks` with each attempted position's status, staging or collection ID, and available quality or failure details. With `import: true`, a download that matches a current collection track stays in Staging as `held` with its collection matches.

To retry a selected position with another source, set its entry in `candidates` to `selection_token` and `candidate_url` from `track.candidates` for that position's artist and title with the mix's track options. With `import: true` and a destination `to_playlist`, `owned` can map reviewed positions to existing collection track IDs. Each position can be fetched or placed. Engine rechecks the selected matches and orders the imported and existing tracks together while preserving the relative order of other playlist tracks. Existing copies report `placed` and the result includes `playlist_id` when the destination was updated. A placement-only request does not download anything or create an `item`.

Reviewed downloads with `import: true` run outside the collection write queue. The job reports `mix.find`, `mix.download`, `mix.check` or `mix.working` with `track_index`, and `mix.waiting` as it enters the write queue. The find and download phases can include item counts. If cancelled during preparation or refused before import, completed downloads can still be found in Staging. During `mix.import` and optional `mix.analyze` the job completes the collection change before releasing the write queue. Undo removes the imported tracks and playlist changes under one history entry and returns the downloads to Staging.

`track.candidates` also reports which collection tracks the search and its candidates name, so a client can show what is already in the collection before anything downloads. `collection_matches` lists the tracks the query names: an "Artist - Title" query matches by artist and title, and any query also matches a track whose title, or artist and title together, equal it. `candidate_matches` maps each matching candidate's `webpage_url` to its tracks; a candidate title without "Artist - Title" takes its artist from the channel or uploader, without a trailing " - Topic". Artists and titles compare without case or repeated whitespace, and titles set aside trailing versions in parentheses or brackets, so `Undertow Signal (Radio Edit)` matches `Undertow Signal (Original Mix)` and another edit of the same title is reported. Each match has `track_id`, `title`, `artist`, `album`, `format`, `bitrate`, `duration` (whole seconds, as Engine stores it) and `same_length`: true when the candidate's advertised duration is within 2 seconds of the track's. Query matches have no duration to compare, so their `same_length` is false. A match compares metadata and an advertised length, never the audio itself.

A fetch or upgrade that continues a selection is refused before any download with a stable code: `invalid_selection_token` (the token is malformed or missing), `selection_expired` (the token is unknown, pruned or unreadable; search again), `selection_mismatch` (the query or acquisition options differ from the search that issued the token) or `candidate_not_listed` (`candidate_url` was not among that search's candidates).

`track.verify` accepts exactly one of `target` (URL or server-local path), `identifier` (collection track), `staging_id`, or the batch forms `paths`, `identifiers`, and `staging_ids`. The operation catalog advertises a limit of 200 for each array. Single selectors return their existing verification report. Array selectors return `status`, `succeeded`, `failed`, and an ordered `results` array. Each entry names its selector (`path`, `identifier`, or `staging_id`), contains the native `result` and carries `error` and `error_code` if the file could not be checked (`file_not_found`, `path_is_directory`, `unsupported_audio_format`, `permission_denied`, or `source_unreachable` for input and network mistakes, instead of `tool_failed`). A report below the requested minimum is a completed check. Per-file failures leave the other reports available. An all-failed batch reports `batch_failed` with its results. Cancelling retains completed reports so clients can check the remaining files. Batch progress reports `processed` and `total` in the `track.verify` phase. Verification is read-only with respect to the collection and may run while Engine DJ Desktop is open. A raw target needs no collection. Completed local-file checks update a rebuildable per-library verdict cache under `.engine-cli/quality/cache.json` keyed by file content hash without creating snapshots or undo records.

Both forms accept `min_bandwidth_khz` and `auto_install`. An omitted or zero `min_bandwidth_khz` uses 19 kHz, the club playback bar that MP3 at 224 kbps and above, Opus averaging 145 kbps or more, AAC at 256 kbps and lossless audio reach. Any other value must be from 0.001 to 100, here and wherever acquisition accepts `min_bandwidth_khz`. Engine and Fetch Track round the minimum to whole Hz. Fetch Track reads a smaller positive value, which rounds to 0 Hz, as unset. The CLI is `track verify [url|path|identifier]`, with `--target` for an explicit URL/path, `--staging-id`, `--min-bandwidth-khz`, and `--auto-install`.

The result is Fetch Track's report: `target`, `status`, and a `verification` object with `duration_seconds`, `codec` (ffprobe codec name), `bitrate_bps`, `bandwidth_hz` (measured cutoff), `bandwidth_rating`, `min_bandwidth_hz`, `min_bitrate_bps`, `meets_minimum`, `low_quality_reasons`, `peak_dbfs`, `rms_dbfs`, `gain_offset_db`, and a diagnostic `status` sentence. `meets_minimum` is the verdict at `min_bandwidth_hz`, the minimum applied: the cutoff reaches it, and the average bitrate reaches `min_bitrate_bps`, the codec's bitrate floor, when one applies. Opus has a 145 kbps floor at minimums of 19 kHz and above, because libopus codes about 20 kHz at every bitrate, so its cutoff does not reflect its quality. The floor is the measured average that nominal 160 kbps VBR, the Opus rate that matches MP3 320 kbps and AAC 256 kbps, reaches on music, since VBR averages below its nominal rate; below a 19 kHz minimum the cutoff alone decides. `bitrate_bps` is measured from the audio packets for codecs with a floor, so VBR streams report their actual average; other codecs report the bitrate their container states. `bitrate_bps` is omitted when the container states none, as for FLAC, and `min_bitrate_bps` when no floor applies. `low_quality_reasons` lists a stable code for each failed check and is omitted when the audio meets the minimum:

| Code | Meaning |
| --- | --- |
| `bandwidth_below_minimum` | The measured cutoff is below `min_bandwidth_hz`. |
| `bitrate_below_minimum` | The average bitrate is below `min_bitrate_bps`, or could not be measured. |

A file can fail only on `bitrate_below_minimum` while its cutoff is above the minimum, as YouTube's best free Opus stream (itag 251, a nominal 128 kbps encode) usually does. Map these codes to guidance; `status` and `bandwidth_rating` are diagnostics. The Fetch Track report embedded in a `track.fetch` result carries the same `verification` object.

`track.tags.inspect`, `track.tags.update`, and `track.artwork.embed` accept exactly one selector: `identifier`, `staging_id`, `path`, or an ordered array `identifiers`, `staging_ids`, or `paths` (at most 200 entries). Single selectors return the ordinary single-file report. Arrays return `{status,succeeded,failed,results:[{identifier|staging_id|path,result,error?,error_code?}]}` in request order, including repeated selectors. A failed file adds its diagnostic `error` and stable `error_code` to its entry. `status` is `success` when every file succeeds, `partial` when some fail, `failed` when all fail, and `cancelled` after cancellation. A partial batch succeeds: the job state is `succeeded` and mutating batches keep their `history_id`, so the completed files can be undone. Only a batch in which every file fails fails the job, with `batch_failed`. Cancellation retains results for files already processed. The CLI prints the same result and still exits unsuccessfully when any file fails.

`track.tags.lookup` identifies files online and suggests their tags. It takes the selectors of `track.tags.inspect` plus `refresh`, `no_cache` and `auto_install`, and changes no file. Each file's `metadata.lookup` says how the lookup ended: `audio` when the recording was recognized from its sound, `text` when a search for its artist and title matched, `no_match` when every service answered and none knew it, and `failed` when a service could not answer, so trying again may find it. With `audio` and `text`, `metadata` holds the match and its `source`. With `no_match` and `failed`, every other `metadata` field is empty.

Tag updates support nullable string overrides `artist`, `title`, `album`, `date`, `genre`, `comment`, plus `lookup`, `artwork`, `source_url`, `refresh`, `dry_run`, `no_cache`, and `auto_install`. Explicit empty strings clear tags. `lookup` is `none` (the default when omitted) or `replace`; any other value is rejected. With `none`, no online lookup runs: only the supplied fields change, and every other embedded tag, the comment, the embedded artwork (unless `artwork` replaces it) and the file name are kept. Results report `source: "Existing tags"`, and a collection track's library entry updates only the matching columns (`date` sets `year`) plus the library artwork when `artwork` is supplied. With `replace`, tag-track identifies the file online and overwrites every field that is not supplied with the match, including the comment provenance and possibly the artwork, and the library entry then follows the whole file. `source_url` is recorded only with `replace` and is rejected otherwise. `refresh` and `no_cache` control cached lookup results and artwork downloads. Preview results preserve comments, including explicitly cleared comments. Artwork embedding accepts the selector, required `artwork` URL/path, and `auto_install`. Inspect accepts the selector and `auto_install`. The CLI commands are `track tags inspect [path|identifier...]`, `track tags update [path|identifier...]`, and `track artwork embed [path|identifier...] --artwork <URL|path>`, with `--path`, `--paths`, `--staging-id`, and `--staging-ids` for explicit selection and hyphenated update flags.

`track.tags.edit` reviews and writes per-file embedded tags for collection tracks. `edits` is an array of up to 200 `{identifier, title?, artist?, album?, genre?, date?, comment?, take?}`; an omitted field is kept, an empty string clears it, and each file carries its own values, so one Title is never written to several files. `take` names fields whose file value is copied into the track's own info instead (the file's date becomes the track's year); a field is either set in the file or taken from it, never both. `date` must be `YYYY`, `YYYY-MM` or `YYYY-MM-DD` (`invalid_tag_date`). `dry_run:true` is a read: it inspects each file's current tags and returns `{files,changed_files,changed_fields,cleared_fields,changed_tracks,can_apply,plan_token}`, where each file has `identifier`, `track_id`, `title`, the stored `path`, `changes` as `{field,before,after}` for exactly the fields whose value changes, `track_changes` likewise for the track info values taken from the file (track value before, file value after, `year` for a taken date), and `error` and `error_code` for a file it cannot plan, such as `invalid_tag_date` for a taken date that is not a date, such as `not_found` or `file_not_found`. A missing or outdated tag tool fails the whole review with `tool_unavailable` or `tool_outdated`. The write requires the same `edits` with that `plan_token`: a file that changed since review is refused with `file_tags_plan_stale`, a plan with nothing to change with `file_tags_unchanged`, both before Desktop checks, snapshots or history. It writes only the reviewed fields, never looks anything up online, rewrites each file in place, and updates only the matching track columns besides the stored file size and edit time. It writes the taken track info values after the files, in the same job, so one undo restores both. If the audio file has already been replaced when its directory sync or matching database commit fails, the job stops before any further files or taken values. The job and file report `history_recovery_required`. The job's `history_id` identifies the pending recovery entry; review and recover it with `library.undo` to restore the original audio and track information before making more collection writes. Collection writes through `track.tags.update` and `track.artwork.embed` also stop on an incomplete file publication. Its result is `{status,succeeded,failed,track_ids,files,updated_tracks,track_info_committed}`; a partial write in which only files failed succeeds and keeps its history, and a write in which every file fails and no taken value is saved fails the job with `batch_failed`. Progress reports phase `track.tags.edit` with item counts. The CLI is `track tags edit --edits <json> [--dry-run] [--plan-token <token>]`.

In that write result, `files` lists in request order each file the write tried to change, with its reviewed `changes`, and each track that only took values, with empty `changes`. A file whose write failed has `error` and `error_code`. `track_changes` lists only the track info values the write saved. All taken values are saved in one transaction after the last file, so `track_changes` is empty on a failed file, and on every file when the write stopped or failed before that transaction committed; tracks that would only have taken values are then not listed and `updated_tracks` is `0`. `succeeded` and `failed` count files, never tracks that only took values, which `updated_tracks` counts with every other track whose taken values were saved. `status` is `success`; `partial` when a file failed or the taken values could not be saved but something was; `failed` when nothing was saved; and `cancelled` when the write stopped before the taken values were committed, which keeps the files already written and saves no taken value. Taken values that could not be saved fail the job with that error even when files were written.

`track_info_committed` is `true` once that transaction committed, also when the write had no value to take, and `false` in every result that ended before it. It describes the library when the write finished, whatever the job's state: a job can still fail afterwards, when history cannot store the library's state after the write. That job is `failed`, or `cancelled` when its context was also cancelled; in both cases its result keeps its `status` and `track_info_committed:true` with the saved `track_changes` and `updated_tracks`, the library holds those values, and its `history_id` names an entry that stays pending; recovering that entry with `library.undo` and `force:true` restores the values from before the write. A result without the field comes from a server older than it: there `track_changes` and `updated_tracks` can name values that were planned and never saved, so trust them only when the job `succeeded`.

A write stopped or refused while it is still reading the files has no result.

Each file and its track row are saved in separate steps: the new file replaces the old one, then the row commits. A write stopped or failing between the two keeps the new file beside the old track info and reports that file as failed.

`track.move` moves one track's audio file to `destination`, a file path or a folder (an existing folder, or a path ending in a separator, keeps the file name); a relative destination is inside the library folder, as stored paths are. `dry_run:true` is a read that returns `{track_id,title,from,to,source,target,conflicts,shared_with,unavailable,can_apply,plan_token}`: the stored path now and after, the absolute `source` and `target`, and every reason it cannot move now as stable codes (`move_unchanged`, `move_source_missing`, `move_target_exists`, `move_shared_file` when another known library uses the file, listed in `shared_with`, and `move_shared_unknown` when a known library listed in `unavailable` could not be read). With `plan_token`, the move applies only that review: a changed track, file or destination is refused with `move_plan_stale` and a review with conflicts with its first conflict code, both before Desktop checks, snapshots or history. Without a token it moves at once, as before. One undo restores the file and the stored path.

`track.artwork.import` sets each track's library cover from the art embedded in its own audio file, without rewriting the audio, for `identifiers` (1–200 tracks). `dry_run:true` is a read that returns `{tracks,changed,replaced,can_apply,plan_token}`, where each track has `identifier`, `track_id`, `title`, `replaces` (the library shows another cover now), `unchanged` (the library cover already is the file's cover), and `error` and `error_code` for a track it cannot use, such as `file_no_artwork`, `file_not_found` or `not_found`. The import requires the same `identifiers` with that `plan_token`: a file or library cover that changed since review is refused with `artwork_import_plan_stale`, and a plan with nothing to change with `artwork_import_unchanged`, both before Desktop checks, snapshots or history. It stores each cover the way an uploaded cover is stored (cropped to a centered square) and returns `{track_ids,changed}`; one undo restores every library cover it changed. The CLI is `track artwork import [identifier...] [--dry-run] [--plan-token <token>]`.

`track.artwork.write` sets one uploaded image as the embedded and library covers for 1–200 tracks. Review with `dry_run:true`, `identifiers`, a base64 `artwork_image` of up to 8 MiB, and `shape`. `crop` fills a square, `pad` fits the complete image in a square, and `keep` preserves the embedded aspect ratio and pads the library cover. The read-only review returns the writable count and per-track replacement flags for the file and library covers, errors for excluded tracks, and a short-lived `plan_token`. Submit only that token to write the reviewed image and targets. An expired or changed plan fails with `file_cover_plan_stale` before snapshots or writes. Each file keeps its path, owner, mode and compressed audio. One history entry restores everything the job wrote. The result lists successful `track_ids`, per-file results in `files`, and `succeeded`, `failed` and `total` counts. The operation requires a Tag Track version that supports prepared artwork.

`track.artwork.apply-album` reviews the library cover on `source_id` for other tracks with the same library album title and embedded album artist. `dry_run:true` returns the batch metadata plan, `album`, `album_artist`, and an `unverified_tracks` count for candidates with unreadable or absent album-artist tags. A different album artist is excluded. Apply with the same `source_id`, `dry_run:false`, and the returned `plan_token`. The token binds the source cover and reviewed tracks to the library. Engine rechecks the plan before enrolling history and inside the write transaction. One Undo restores the changed library references. The operation uses existing artwork and reads audio tags without rewriting any audio or artwork files.

`library.folders` lists the folders a track's audio may move into: `{roots,path,parent?,folders}`, where `roots` are the library's own folder (`Library`) and the computer's Music folder (`Music`) when they exist, `path` the listed folder (the first root when `path` is omitted), `parent` the folder above it while still inside a root, and `folders` its visible child folders by name. A path outside every root is refused with `folder_outside_roots`. It is a read.

Raw file mutations resolve collection ownership, including symlink and hard-link aliases, before execution. Collection files use the normal desktop guard, snapshot, metadata update, and undo workflow. Staged files update their manifests and retain staging undo. Other files use durable file history. Collection and other files are rewritten in place, only after verifying compressed audio packets are unchanged: the new bytes go to a temporary file in the same folder that takes the original's mode and owner, then rename over it atomically, so the path and file name never change and no second copy is left behind. History keeps the original bytes, and undo restores them at the same path. A file that changed since its bytes were preserved is refused and left alone. Native outputs must remain inside a private workspace and preserve the file extension. A failed validation retains the original file; undo restores completed replacements.

`library.tag-copies.repair` folds the copies that tag and artwork writes made before they wrote in place: a track stored as `<name>-upgraded-<digits>.<ext>` (suffixes can repeat) is pointed back at `<name>.<ext>`. `dry_run:true` is a read that returns `{folds,skipped,can_apply,plan_token}`. Each fold names `track_id`, `title`, the stored `from` and `to` paths, `replaces_original` when the original file still exists and is overwritten with the copy's bytes (keeping the original's mode and owner), and `removes`, the stored paths of unused intermediate copies from repeated edits. A copy folds only when its compressed audio packets match the original's, so Upgrade audio replacements, which share the naming, are skipped with `tag_copy_audio_differs`; `tag_copy_original_in_use` marks an original another track points at, and `tag_copy_missing` a copy that is gone. The apply requires `plan_token`; a plan whose files or tracks changed is refused with `tag_copies_stale`, and a plan with nothing to fold with `tag_copies_none`, both before Desktop checks, snapshots or history. It returns `{track_ids,folded,removed}`, and one undo restores every copy, original and stored path. The CLI is `library tag-copies repair [--dry-run] [--plan-token <token>]`.

Engine requires `fetch-track` 1.12.1, `fetch-mix` 2.1.4, and `tag-track` 1.6.0 or newer, the releases providing its machine interfaces. Before running one, Engine reads its `--version` and refuses a missing tool with `tool_unavailable` or an older or unrecognized version with `tool_outdated`; `dev` builds pass the version check. With `auto_install:true`, Engine first installs a missing tool or updates an outdated one into the managed tool directory, then runs it only when the installed release meets the requirement; a failed download reports `tool_install_failed`, and a latest release that is still too old reports `tool_outdated`. The same option asks the tool to install its own missing dependencies.

`tool.inspect` reports `version`, `minimum_version`, executable availability (`available`), whether the tool meets Engine's requirement (`satisfied`), and machine-interface support (`native_json`). A satisfied version is confirmed by safely probing `--json dependencies`; inspection never installs anything. Supported tools include their typed dependency reports, including unsatisfied dependencies. Unsatisfied tools return `tool_unavailable` or `tool_outdated` with an actionable message and are not probed.

`tool.upgrade` installs the tool's latest GitHub release into Engine's managed tool directory (`$XDG_DATA_HOME/engine-cli/bin`, falling back to `~/.local/share/engine-cli/bin`) through godeps, without running the installed tool's own updater. At startup and after installation, godeps keeps satisfying external copies first and promotes a satisfying managed copy when the external version is outdated or unreadable. Missing external tools use their managed copies. Because managed executables share a directory, promoting it for one tool also promotes the others. The result reports the active `version`, with `status` `success`, or `current` when the satisfied active version did not change. A newer managed download may remain behind an already satisfying external copy. Download failures return `tool_install_failed`; a release that still does not meet the requirement returns `tool_outdated`. `tool.dependencies.*` manage the tool's own upstream dependencies through that tool.

`tools.inspect` accepts optional `check_updates` (default false) and returns `{tools,dependencies,complete,updates_checked}` from fresh checks of every managed tool. Each dependency appears once, sorted by name, with `minimum_version` (the highest known requirement), `installed_versions`, `installed`, `satisfied`, `verified`, `required_by`, and `contexts`. A context contains `tool`, `installed`, `detected_version`, `minimum_version`, `satisfied`, and optional `error_code`. Engine's own managed-tool requirement uses context `engine-cli`, so a managed tool required by another tool shares one row. Version ordering uses godeps, including numeric and date versions. Every observed copy must meet the highest requirement; failed checks, missing reports, unknown versions, or unexplained parent failures prevent `verified` and `satisfied`. `complete:false` means the complete set of requiring contexts could not be established. Child inspection and execution use the same tool-specific managed binary directory before the inherited `PATH`.

With `check_updates:true`, each dependency adds its official `website`, latest upstream `available_version`, or stable `update_error_code:tool_update_check_failed` on release lookup failure. Failed release lookups do not invalidate installed-version evidence. Release checks never install tools. FFmpeg and ffprobe share the latest official source release; system package versions may differ. `staging.retry` accepts `skip_install:true` to prevent installation, regardless of saved settings or `auto_install`. Otherwise `auto_install:true` allows installation, and omitting it or passing false preserves the saved setting.

`tools.dependencies.install` and `tools.dependencies.update` require a nonempty `dependencies` array of names from inspection. They run as one serialized system job, discover the requiring contexts again, deduplicate selected names, and install missing copies or update installed copies in each known context. Managed tools are included through Engine's release installer. One user action covers the copies; separately owned installers can still invoke the same underlying package manager. Unknown selected names fail before any mutation.

Mutation results contain `status` (`success`, `partial`, or `error`) and `receipts`, each with `name`, `tool`, actual `action` (`install` or `update`), `status` (`success`, `current`, or `error`), and optional `error_code`. Completed receipts survive later failure or cancellation. Incomplete preflight inspection permits known-context repair but adds top-level `error_code:dependency_check_incomplete` and prevents overall success. Mutations do not return refreshed readiness; submit a separate `tools.inspect` after every terminal outcome. The matching commands are `engine-cli tools inspect --json` and `engine-cli tools dependencies install|update --dependencies <names> --json`.

`track.upgrade` accepts the same acquisition options as `track.fetch`: `sources`, `skip_verify`, `skip_metadata`, `no_cache`, `auto_install`, `min_bandwidth_khz`, nullable `confirm_fingerprint`, and `js_runtime`. Omitting fingerprint confirmation preserves the upstream default; explicitly setting `false` disables it. Engine independently verifies replacement quality even when upstream verification is skipped. Every replacement must still measure at least 16 kHz. An omitted or zero `min_bandwidth_khz` uses 19 kHz, both for acquisition and for the comparison with the original. A file meets the minimum when Fetch Track's verdict (`meets_minimum`, as `track.verify` reports it) passes at that minimum: its measured cutoff is at or above it and, for Opus at minimums of 19 kHz and above, its average bitrate reaches 145 kbps. Engine verifies the original against the same minimum, and an upgrade whose verdict is missing or was judged against another minimum fails. A replacement that meets the minimum wins over an original that does not at any length, and one that does not is refused when the original does. Two files that both meet it count as equal in quality, so only a replacement more than 1 s longer wins. When neither meets it and either file's only `low_quality_reasons` code is `bitrate_below_minimum`, that file's cutoff does not grade it, so the two count as equal in quality and only a replacement more than 1 s longer wins. Between other files that both miss it, a replacement whose cutoff is at least 0.5 kHz higher wins at any length, one at least 0.5 kHz lower is refused, and otherwise only a replacement more than 1 s longer wins. Lengths are the files' probed durations, and lengths within 1 s count as the same, so encoder padding never makes a copy of the same edit longer. At the default minimum, a 320 kbps radio edit therefore never replaces a 256 kbps extended mix, lossless audio of the same length does not replace a 320 kbps file, and a 320 kbps or lossless copy of the same edit replaces a 192 kbps original. Refused replacements leave the original in place and fail with a stable code: `upgrade_replacement_below_minimum` when the original meets the minimum and the replacement does not, `upgrade_lower_bandwidth` when neither does, neither falls short only of its bitrate floor, and the replacement's cutoff is at least 0.5 kHz lower, and `upgrade_not_longer` when neither wins on quality and the replacement is not more than 1 s longer. These three report what the rule compared as the failed job's `result`: `min_bandwidth_hz` and, for `original` and `replacement`, `duration_seconds`, `bandwidth_hz`, `meets_minimum`, and `low_quality_reasons` with the codes `track.verify` documents, omitted when the file meets the minimum. Refusals before that comparison report no result: `upgrade_replacement_below_floor` for a replacement under 16 kHz, `upgrade_replacement_silent` for digital silence, and `upgrade_unsupported_format` for a format Engine DJ cannot play. Because Engine runs Fetch Track itself for upgrades, it checks the release after validating the request and before any download: an outdated release fails with `tool_outdated`, a missing one with `tool_unavailable`, and `auto_install:true` installs or updates it first. A Fetch Track result without a quality verdict also fails with `tool_outdated`. Curated metadata, playlist membership, the original audio, snapshot protection, and undo remain part of the upgrade operation.

To upgrade from a reviewed source, first call `track.candidates`, then supply its `selection_token`, a listed `candidate_url`, and the exact original `query` and acquisition options to `track.upgrade`, together with the collection `identifier` and timing choice. Tokens bind the original request and permitted candidate URLs; an arbitrary URL without a matching token is rejected before acquisition. The equivalent CLI supports `track upgrade <id|path> --query <query> --selection-token <token> --candidate-url <url>` and the corresponding hyphenated acquisition flags. `--json` writes the same upgrade result as the API to stdout: `track_id`, the replacement `path`, `original_path`, `timing_cleared`, and `reanalysis_required`. A refusal that compared both files writes that comparison instead and exits unsuccessfully. Progress and the undo operation ID go to stderr in JSON mode.

#### Preparing and applying exact replacement audio

`track.upgrade` with `dry_run:true` and the track's `identifier` prepares one replacement. Supply a `staging_id` or the exact `query`, `selection_token`, `candidate_url` and acquisition options used to choose an online source. The staged file stays in Staging. Preparation verifies the audio and prepares its curated tags in a private workspace. It runs as a read, including while Engine DJ Desktop is running. It creates no collection snapshot or undo and refuses `auto_install` and `skip_verify`.

The result contains `track_id`, the replacement `file_type`, its proposed `target_name`, and `plan_token`, plus `original`, `replacement`, `min_bandwidth_hz`, and `same_length` from the same quality rule described above. Only that library and track can apply the token. While the plan is active, `GET /v1/upgrades/{token}/audio` streams the prepared replacement audio (with the same browser origin guard as track audio) and `POST /v1/upgrades/{token}/pcm` creates a bounded PCM generation for A/B deck auditioning; expired or unknown tokens return `404 upgrade_preview_unavailable`. A server retains up to 32 unexpired replacements for 30 minutes each and frees them when applied, expired or shut down. `upgrade_review_limit` means the library already holds 32 reviews.

Apply by sending `identifier` as the reviewed track's numeric ID, `plan_token`, and either `keep_timing` or `clear_timing` when timing exists (omitting both when saved timing exists fails with `upgrade_timing_choice_required`). Apply checks Desktop first and then the track metadata, saved timing, original audio and reviewed name before installing the prepared bytes. A Desktop refusal keeps the plan. A consumed, expired or changed plan fails with `upgrade_plan_stale`. When `clear_timing:true` is applied, Engine removes saved cues, loops, and beat grid and runs BPM, key, and beat-grid analysis on the replacement in the same job and undo record, returning the `analysis` outcome and setting `reanalysis_required:false` once a grid is written. Use the keyed request API to recover an unobserved apply without resubmitting the write.

Reviewed apply installs the replacement beside the original under the same stem, with the reviewed extension and a numbered name if a file already used it during preparation. It keeps the original file mode and ownership where supported. The original bytes move into Undo history, alongside the database changes and the new audio path. Undo restores the original and removes the replacement. Apply refuses shared original audio with `upgrade_shared_audio` and uncertain references with `upgrade_shared_unknown`. A symbolic link or other unsupported original is refused with `upgrade_source_unsupported`, and inability to find a free replacement name is `upgrade_destination_unavailable`. The apply result includes the measured `comparison`. The original one-step request keeps its existing file naming and retention behavior.

### Removing tracks with their audio

`track.rm` with `delete_file:true` deletes a track's audio file only when nothing left uses it: no track of this library that stays after the request, and no other known library (the shared-file check of `library.delete` and `library.media.aggregate`, hidden libraries included). Symbolic links, hard links and other spellings of one file count as the same file. Every removed track leaves the collection either way. A known library that cannot be read, such as one on a disconnected drive, might use the file, so the file stays. So does it while the audio path of a track that stays, here or in another known library, cannot be resolved for any reason other than that nothing exists there, such as a folder without access. Another folder holding this library's own `m.db` is this library. When several removed tracks share a file, it is deleted, under each name those tracks stored, once the last of them left; a request that stops before that track keeps the file.

To review the audio files before removing tracks, send the same `tracks` with `delete_file:true,dry_run:true`. This read returns `file_count`, `total_bytes`, and `plan_token` for distinct, existing regular files eligible for deletion. The byte total is the size of those files, and undo history retains their contents. Omit `dry_run` and include the token to apply the reviewed removal. A changed plan returns `remove_plan_stale` before removing any track. If a file changes after that check or cannot be preserved for undo, it stays on disk and the track's result reports it.

The track leaves the collection first and its file is deleted after that is committed. A track whose row cannot be removed keeps its file and ends the request. A file that cannot be saved for Undo or deleted stays on disk, the removal succeeds and the request continues; a request cancelled in between leaves the file too.

Each result entry reports `file`:

| `file` | Meaning |
| --- | --- |
| `deleted` | The name this track stored was deleted. Undo restores it with the track. |
| `not_deleted` | Nothing else uses the file, but the name this track stored stayed on disk: it could not be saved for Undo or deleted (Undo history saves no symbolic links), or the request was cancelled first. |
| `shared` | The file stayed. `shared_tracks` lists the track IDs of this library that use it and `shared_with` the paths of the other known libraries that use it. |
| `unverified` | The file stayed because something might use it: the known libraries in `unavailable` could not be read, or an audio path could not be resolved. `unavailable` lists libraries only and is omitted when a path alone is the reason; then it is the path of this track, of another track of this library, or of a track in a known library. |
| `missing` | The track had no audio file on disk. |

Empty lists are omitted; a `shared` entry also lists `unavailable` libraries. When the list of known libraries itself cannot be read, the request fails before it removes anything. Without `delete_file`, entries carry only `track_id` and no other library is read.

### Collection tag lookup

`track.metadata.lookup` accepts either `track_ids` (unique positive IDs) or `playlist_id`. Up to 500 distinct tracks are looked up through the Tag Track preview. A match must have a provider source and exactly matching title and artist after case and whitespace normalization. A file no service recognizes and a mismatching version are `no_match`; a file whose lookup a service could not answer is `lookup_failed`. Neither supplies proposals. The result contains `tracks` in selection order, each with `track_id`, `title`, `artist`, `status`, optional `source` and `changes` using the same before/after values as batch review. The statuses are `matched`, `no_match`, `no_new_values`, `already_filled`, `file_unavailable`, `lookup_failed` and `track_missing`. By default only blank album, genre and year can be proposed. Set `replace_existing:true` to request alternatives for filled fields as well. Lookup leaves collection data, audio files and Undo history alone.

`track.metadata.lookup-apply` accepts `picks`, each with a unique `track_id` and at least one proposed `album`, `genre` or `year`. Omit tracks and fields to exclude them. Set `dry_run:true` for an exact batch edit plan. Apply the same picks and `replace_existing` policy with its `plan_token`. In blank-only mode the preview and write preserve any field that has acquired a value. A stale plan refuses the entire write. The apply is Desktop-protected and uses one collection transaction, safety snapshot and Undo record. Use the file tag editor separately for embedded audio tags.

### Collection editing and artwork

`track.update` accepts `identifier` plus any supplied `title`, `artist`, `album`, `genre`, `comment`, `label`, `composer`, `remixer`, `year`, `rating_stars`, and `key`. At least one editable field is required. Omitted fields remain unchanged. Optional text can be cleared with an empty string; titles must contain text. Year is an integer from 0 to 9999, with 0 clearing the year. Rating is an integer from 0 (unrated) to 5 stars. Key is Engine's musical-key index from 0 to 23, with -1 clearing the key: even indexes walk the circle of fifths from C major (0, Camelot 8B, Open Key 1d), and each odd index is the preceding major's relative minor (1 is A minor, 8A, 1m; 23 is D minor, 7A, 12m). Track responses report the same index as `key`, which is `null` without a key; analyzed tracks without a detected key can also report -1. Editing the key changes the collection's key and leaves the analysis saved in `PerformanceData` untouched. Track responses include `ratingStars`; the stored `rating` field uses Engine's 0–100 scale. These edits change collection metadata, leave audio files and saved timing untouched, and support ordinary snapshots and undo. JSON null does not clear a field.

Track details and collection rows include an opaque `metadataRevision`. Pass the revision read by the editor as `expected_revision` to `track.update` or within the multipart `metadata` object. Engine compares it inside the write transaction. A missing or changed track fails with `track_changed_since_view` without saving any part of the edit. To overwrite deliberately, read the current track and submit its revision with the new edit.

`GET /v1/tracks/revision` returns `{"revision":"…"}` for the current library, including when called through a library-scoped route. A changed signal tells clients to refresh visible data. Use individual track revisions to guard writes.

The matching CLI command is `engine-cli track update <tr|id|path>` with `--title`, `--artist`, `--album`, `--genre`, `--comment`, `--label`, `--composer`, `--remixer`, `--year`, `--rating`, `--key`, `--artwork <path>`, and `--clear-artwork` flags. `--key` takes a key in Camelot (`8A`), Open Key (`1m`), or by name (`Am`, `F#m`, `Bb`, `A minor`); `none` clears it. `--json` prints `{"track_id":<id>}`. Only supplied flags change fields.

`track.batch.update` accepts `identifiers` (1–500 track IDs, stable references, or exact stored paths) with shared scalar metadata fields and optional library artwork, and/or per-track `tracks` (1–500 entries of `{"identifier":"…","fields":{…},"baseline":{…}}`, using the same scalar metadata fields), plus optional `report_id` (hydrates baselines from a saved suggestion report) and `exclude` (keeps excluded tracks visible in the review plan without writing them, bound into `plan_token`). When baselines are supplied or hydrated from `report_id`, each reviewed track reports `suggestion_state` (`"pending"`, `"already_applied"`, or `"edited_since"` with `edited_fields`) and the plan reports `cleared_fields`. Combined distinct tracks across `identifiers` and `tracks` are capped at 500; when both supply the same field for a track, the per-track entry takes precedence. It applies every change in one transaction, with one safety snapshot and one undo record. All selectors resolve before writing; shared aliases are deduplicated in first-seen order while duplicate resolved tracks in `tracks` are rejected. A missing track fails with `not_found` before any snapshot; any failed write rolls the entire transaction back. Desktop protection and cancellation apply through the ordinary collection-write pipeline. Omitted or null fields stay unchanged, empty text clears optional text, and numeric clearing uses the values above. Only fields whose value changes are written, so a track that already has every value keeps its edit time; empty text, year 0, unrated and no key all count as empty.

Set the same cover on the selected tracks with `artwork_image` (base64-encoded JPEG, PNG, or GIF, up to 8 MiB decoded and 40 megapixels), or remove their library covers with `clear_artwork:true`. Omit both to keep their covers. Engine normalizes the image once and shares the resulting artwork across the selected tracks. The operation updates library artwork only. Embedded tags, embedded artwork, and audio files are kept. Artwork changes always require review and its `plan_token`. The review's `artwork` change values are normalized image hashes or `null` for absent artwork, with `true` for an existing incomplete artwork reference. Job parameters omit the uploaded image bytes.

To guard a batch against changes since it was opened, pass `expected_revisions` with the numeric ID of each resolved track mapped to its `metadataRevision`. A missing or mismatched revision rejects the complete batch with `track_changed_since_view`. The comparison also applies to dry runs and repeats inside the write transaction.

Review a batch edit before applying it, or apply it at once for an in-place edit:

1. Submit `dry_run:true`. The review is a collection read, available while Desktop runs, and creates no snapshot or history. Its result has `selected_tracks`, `changed_tracks`, `changed_fields`, `can_apply`, `plan_token`, `tracks` and `unresolved`. Each entry in `tracks` has `track_id`, `title` (the display title, or the filename without its extension) and `changes`, every one a `field` (the request name, such as `artist`, `year`, `rating_stars` or `key`) with `before` and `after` JSON values; `null` means the field is empty. Unchanged tracks have no changes. `unresolved` lists selectors that name no track, each with `identifier` and `error_code` `not_found`. `can_apply` is false when a selector is unresolved or nothing changes.
2. Submit identical options with `dry_run:false` and the exact `plan_token`. The token binds the library identity and location, every resolved track's origin, path, edit time and current values of the edited fields, and the values to write. A stale token fails with `metadata_edit_stale`, and a reviewed plan that changes nothing fails with `metadata_edit_unchanged`, both before any snapshot or history entry; the check repeats inside the write transaction. Scalar-only edits may apply at once without a `plan_token`, as an in-place edit such as a rating does.
3. The result is `{track_ids, changed_fields, tracks}` from the plan the transaction applied: the IDs of the tracks it changed and each one's per-field `before` and `after` values. No post-commit entity read is needed; one undo restores the batch.

Use `engine-cli track batch update <tr|id|path...>` with the flags above for the same behavior. For example, `engine-cli track batch update 5 6 --artist "Various artists" --album "" --json` sets both artists and clears both albums. Add `--dry-run` to review, then apply with identical flags and `--plan-token <reviewed-token>`. `--json` prints the review or the result above; one undo restores the complete edit.

`track.batch.find-replace` reviews and applies per-track text transformations. Supply `identifiers` (1–500 selectors, with aliases deduplicated), `fields` (any of `title`, `artist`, `album`, `genre`, `comment`, `label`, `composer`, `remixer`), nonempty `find`, and `replacement` (required; an empty string removes matches). `mode` defaults to `literal`; `regex` uses Go regular expressions and `$1`/`${name}` replacement capture expansion. Dollar signs remain literal in literal mode. Matching is Unicode case-insensitive unless `match_case:true`. All nonoverlapping matches are replaced; null fields remain null. Find text is limited to 4096 bytes and replacement text to 65536 bytes.

Resource limits apply to preview and apply before safety enrollment: each source evidence text value and transformed field is limited to 1 MiB. Source evidence (library UUID, selected track origins/paths/timestamps and all eight text fields) is limited to 16 MiB total; transformed field outputs are separately limited to 16 MiB total. Selectors are limited to 1 MiB each and 16 MiB total. Metadata byte lengths are checked in the transaction before text hydration. Each field permits at most 65536 matches, further limited so its native match-index integers occupy at most 8 MiB. Regex expansion is checked before allocation using Go's native template expansion to count literal bytes and capture references, conservatively multiplying the reference count by the largest participating capture (including the full match). This can reject a mixed-capture template whose exact expansion would fit. Literal replacement uses its exact byte length. Exceeding any budget fails with `metadata_transform_too_large`; select fewer tracks, smaller fields or a smaller replacement. Context cancellation is checked between matching, expansion, fields and tracks; rejected requests create no snapshot or history entry.

1. Submit `dry_run:true`. Preview is a collection read, available while Desktop runs, and creates no snapshots or history. The result includes `selected_tracks`, `changed_tracks`, `changed_fields`, `can_apply`, `plan_token`, and `tracks`. Each track supplies `track_id`, the reviewed `title` and `artist` (empty when the artist is unset), and `changes`; each change contains `field`, `before`, `after`, and an optional stable `error_code`. A blank resulting title has `metadata_title_required` and prevents the entire apply. No matching changes also yields `can_apply:false`.
2. Review the per-track changes. Cancellation or abandoning the preview changes nothing. Changing selection, match options, or replacement text requires another preview.
3. Submit identical options with `dry_run:false` and the exact `plan_token`. The review binds library identity/location, resolved track origins, paths, metadata values including nulls, and options. Missing or stale tokens fail with `metadata_transform_stale`; a reviewed plan without applicable changes fails with `metadata_transform_unavailable`. Validation precedes Desktop checks, safety snapshots and history, and repeats within the write transaction. Fresh Desktop protection, one safety snapshot and one undo record cover the whole batch. Any failed write or cancellation before commit rolls back every replacement. Audio, artwork, numeric metadata and saved performance are preserved. The result is `{track_ids,changed_fields}`, captured from the committed edits; one undo restores the batch.

The equivalent command is `engine-cli track batch find-replace <tr|id|path...> --fields title,artist --find 'DJ ' --replacement '' --dry-run [--json]`. Apply with identical flags, omit `--dry-run`, and add `--plan-token <reviewed-token>`. Match options are `--mode literal|regex` and `--match-case`. Quote regex replacement expressions in the shell to preserve dollar signs. Human output shows each field's before/after values; JSON goes only to stdout, with progress and undo operation IDs on stderr.

`track.genre.merge` takes 1–128 distinct source `values` and a nonempty `canonical` genre. It previews every track whose entire saved genre equals a source value, matching case and whitespace exactly. Apply with the same values and canonical spelling and the reviewed `plan_token`. The operation reselects matching rows in the metadata transaction and refuses stale reviews, including newly matching tracks. Preview is read-only. Apply uses Desktop protection and one snapshot and undo record. The existing metadata evidence and output bounds apply.

`track.batch.capitalize` uses the same selection, eight text fields, exact before/after review, resource limits, Desktop protection, transaction, snapshot and undo contract as find/replace. Supply `identifiers`, `fields`, and `recipe` (`fix_case`, `smart_title`, `upper`, `lower`, or `title`). Optional `language` is a BCP 47 tag, for example `tr` or `nl`; empty uses language-neutral Unicode casing, independent of the server locale. Optional `exclude` omits specific `{track_id, field}` entries and is bound into `plan_token`.

`track.batch.transform` runs 1–16 ordered cleanup `steps` over explicit `identifiers` (1–500), `playlist_id` (all direct members), or `library:true` (every track in the library) under one reviewed `plan_token`, one snapshot, and one undo record. Step kinds are `find_replace` (with optional `trim_spaces:true`), `trim_spaces`, `capitalize` (`fix_case`, `smart_title`, `title`, `lower`, `upper`), and `split_artist_title` (splits `title` into `artist` and `title`, defaulting to `only_empty_artist:true` and separator `" - "`). Rows with an `error_code` (`metadata_title_required`, `metadata_split_artist_empty`) start excluded and never block valid rows. Optional `exclude` omits specific `{track_id, field}` entries (empty `field` excludes the track). Optional `keep_as_written_add` and `keep_as_written_remove` preview and commit changes to the library's `.engine-cli/keep-as-written.json` spelling list in the same undoable transaction; dry runs report saved and draft kept matches in `kept_as_written`, and a spelling-only plan returns a valid `plan_token` with `can_apply:true`.

1. Submit `dry_run:true` and inspect the per-track proposed values. An unchanged batch has `can_apply:false` and cannot be applied.
2. Apply the identical selection, fields, recipe and language with `dry_run:false` and the exact `plan_token`. Any option or evidence change invalidates consent. Validation and output expansion limits precede safety enrollment and repeat within the transaction.
3. Inspect the affected `track_ids` and `changed_fields`. One undo restores the entire batch; audio, artwork, numeric metadata and performance data are preserved.

The equivalent command is `engine-cli track batch capitalize <tr|id|path...> --fields title,artist --recipe upper --dry-run [--language tr] [--json]`. Apply with identical flags, omit `--dry-run`, and supply `--plan-token <reviewed-token>`. Human output shows before/after values; JSON uses the same review and result shapes as find/replace.

`playlist.rename` accepts `identifier` and a nonempty `title`, preserving playlist identity, parent, and memberships. The matching command is `engine-cli playlist rename <pl|id> <name> [--json]`. Renaming uses the same snapshot, desktop protection, and undo handling as other collection mutations.

Playlist rename and move update saved Smartlist parent and sibling paths for the entire moved or renamed subtree in the same database transaction. Moves also reconnect the Smartlist chain at the old position and insert the playlist after the Smartlists preceding its new position. Playlist removal deletes Smartlists beneath the removed subtree and reconnects preceding Smartlists to the following sibling chain. A folder containing ordinary playlists or saved Smartlists requires `force:true` (`playlist rm --force`). Rule data remains opaque and unchanged; these operations do not evaluate or edit Smartlist rules. Undo restores both ordinary playlist rows and saved Smartlist paths, order, and rules.

Libraries using a native schema without the optional `Smartlist` table retain ordinary playlist rename, move, removal, and Undo behavior. These operations do not create or migrate that table. If the table exists but cannot be queried or updated, the mutation fails and rolls back rather than ignoring the saved data.

### Playlist tree

`playlist.tree` accepts no parameters and reads ordinary playlists, membership counts and saved Smartlists from one read-only snapshot. It returns `{nodes,issues}`. `nodes` is the root folder's children in native sibling order: each Smartlist chain appears immediately before the ordinary sibling its last row names in `nextPlaylistPath`, and a chain whose last row names no successor ends its folder.

Each node has `kind`, `title` and `parentId`. Playlist nodes (`kind:"playlist"`) add `id`, `trackCount` and, when they have children, `subtreeTrackCount` (the deduplicated count of tracks across the folder and its descendant ordinary playlists) and `children`. Smartlist nodes (`kind:"smartlist"`) add `uuid`, the stored `listUuid`, `readOnly`, which is true when Engine DJ would not edit the rule document: its `rv` is not the integer 1 or 2, and `trackCount` when its rules can be evaluated. Rules that are not a JSON document are also reported read-only; what Desktop shows for them has not been observed. Rules with a later `v` do not make a list read-only; Desktop skips them when reading. Smartlists are leaves; their rules and membership are not returned.

A saved Smartlist whose links do not resolve is left out of `nodes` and listed in `issues` as `{uuid,title,code}`, so the rest of the tree stays usable. Codes are the detector's: `parent_path_unresolved`, `next_path_unresolved`, `sibling_link_invalid` (including a healthy row whose chain passes through a damaged one), `sibling_cycle` and `identity_invalid`. The read never repairs them; `library.smartlist-repair.preview` reviews a repair. A library without a `Smartlist` table returns only playlists. Like other collection reads, a pending Smartlist repair refuses with `smartlist_repair_pending`. `playlist.list` is unchanged and lists ordinary playlists only.

### Smartlist rules

`smartlist.catalog` reads the CLI-owned filter/condition catalog and editor types without changing the library. A number or length filter adds `max`, the largest whole number it accepts (Year 9999; a length in seconds), and File type adds `pattern`, the regular expression its value must fully match. `smartlist.get` accepts `uuid` and an optional IANA `time_zone` and returns `uuid`, `title`, `revision`, `read_only`, `match`, `rules` and `time_zone`. For each Date added equality rule, `date_added_bounds` maps its zero-based position in `rules` to the inclusive start and end epoch seconds stored by Engine. The requested time zone affects display dates and leaves those boundaries intact. Read-only documents report `smartlist_rules_newer_format` for a newer document or rule version, and `smartlist_rules_unreadable` otherwise. Their `rules` contain only recognizable saved rules in their original order, with each original index preserved. When the saved array is readable, `rule_count` gives its total size, including rules unavailable for display. Rule updates still refuse a read-only document with `smartlist_rules_read_only`. Title-only rename preserves its saved rules.

`smartlist.create` accepts `title`, optional ordinary `parent_id` (zero means root), `match` (`all` or `one`), one to eight `rules`, and optional `time_zone`. Each rule contains catalog `filter` and `condition` IDs, string `value`, and optional string `upper` for ranges. The CLI validates types, bounds and native encodings. Numbers are whole numbers of 0 or more, written without signs, exponents or leading zeros, because Desktop binds the digits it finds in a saved value as integers; a BPM or Year that Desktop saved with leading zeros, such as `0120`, reads as `120`, and its saved text stays as it is until that rule is edited; dates are `YYYY-MM-DD` days whose local midnight in the rule time zone is on or after the Unix epoch, so 1970-01-01 is refused in zones ahead of UTC; lengths are seconds or `minutes:SS`. A blank text value is accepted for ordinary text filters and encoded like any other value, so its meaning depends on the condition: `contains` with a blank value is stored as `LIKE '%%'`, which Desktop evaluates as a match on every track that has the field, while `is equal to` and `does not contain` store `= ''` and `NOT LIKE '%%'`, different comparisons. File type requires a value and refuses a blank one with `required`. It appends the new UUID to a validated sibling chain and records native creation time. A damaged chain requires repair first.

`smartlist.update` takes `uuid`, `title`, the exact read `revision`, and the same rule document. Preserve each unchanged row's `original_index` from the read response: this retains native date boundaries and versions even after other rows are removed. New rows omit it. Invalid or duplicated source indexes are refused. An unchanged document preserves its original bytes. Updates change only title and rules; links and edit time remain unchanged. Both writes return `{ "uuid": "..." }` through the ordinary Desktop-protected snapshot/Undo pipeline. Undo removes a created row and restores affected sibling links, or restores the prior edited document.

Same-parent Smartlist names must be unique, treating NULL and empty root paths equivalently; ordinary playlist names form a separate namespace. Stable refusal codes include `smartlist_name_conflict`, `smartlist_changed`, `smartlist_not_found`, `smartlist_rules_read_only`, `smartlist_rules_invalid`, `smartlist_parent_not_found`, `smartlist_paths_damaged` and `smartlist_schema_unavailable`. A rule Engine refuses fails the job with `smartlist_rules_invalid` in its `error` and leaves `invalid_rule` as its `result`. For example, `GET /v1/jobs/{id}` for a save whose second rule's range runs downward returns a failed job with `"error":{"code":"smartlist_rules_invalid","message":"..."}` and `"result":{"invalid_rule":{"index":1,"field":"upper","reason":"range_order"}}`. `invalid_rule` holds the zero-based rule `index` in the request, the `field` at fault (`filter`, `condition`, `value`, `upper` or `original_index`) and a stable `reason`: `required`, `whole_number`, `too_large` (above the catalog `max`), `range_order` (an upper value below the lower), `duration`, `date`, `file_type`, `choice` (not a listed key, rating or yes/no value) or `unsupported`. A refused blank name, match, rule count or time zone has the same code and no result; a name already used under the same parent is `smartlist_name_conflict` instead. The catalog and persisted rules do not materialize track membership.

`POST /v1/libraries/{library}/smartlists/preview` accepts the same `match`, `rules` and optional `time_zone` as a new definition. Supply `uuid` and the exact saved `revision` to preview edits with the same unchanged-rule encoding as an update, or supply only `uuid` to read the current saved matches. A stale draft returns `smartlist_changed`. One read returns `track_count`, `total_seconds`, `library_count`, the cumulative `rule_counts` in editor order, and a `sample` of up to 20 tracks in local track-ID order. Each track has `id`, `title`, `artist`, and nullable `bpm` and `key`. The preview can run while Desktop is open and creates no job, snapshot or Undo entry. Cancelling the request cancels the read.

### Smartlist conversion

`smartlist.convert.preview` requires `uuid` and accepts optional `title` and `parent_id`. Omit the parent to use the source's folder, or pass 0 for the library root. Omit the title to use the source title with the first available numeric suffix when needed. Engine avoids names held by either kind of sibling and ordinary path aliases across the library, including titles containing semicolons. An explicit occupied name refuses with `smartlist_conversion_name_conflict`. The plan returns `{uuid,title,parent_id,parent_path,track_count,tracks,can_apply,plan_token}`. The tracks contain `id`, `title` and `artist` in the exact order the new playlist will use. Empty matches report `can_apply:false`. Unsupported rules refuse with `smartlist_rules_unsupported`.

`smartlist.convert` requires `uuid` and the reviewed `plan_token`. Pass the same requested title and parent used for the preview. Engine re-evaluates the rules, ordered matches, parent and name inside the write transaction. A changed plan refuses with `smartlist_conversion_changed`. Empty matches refuse with `smartlist_conversion_empty`. Engine appends an ordinary playlist after all siblings and inserts memberships in ascending local track-ID order using their native origin identities. The source Smartlist and rule bytes stay intact. Engine validates the final native links before commit. The result is `{uuid,playlist_id,title,track_count}`, captured before commit. Fresh Desktop protection, a snapshot and Undo apply. Undo restores the exact native rows and links. Later track metadata changes only affect future Smartlist evaluations.

### Saved Smartlist link repair

`smartlist.tracks` requires `uuid` and returns the same track fields as `track.list`, ordered by local track ID. It is a collection read: native rules are validated and compiled with allowlisted columns/operators and bound parameters on every request. No Smartlist memberships are written to `PlaylistEntity`, and the operation creates no snapshot or Undo entry. Missing identities return `smartlist_not_found`; unsupported rule documents return `smartlist_rules_unsupported` without partial tracks. An empty match is `[]`.

Saved Stems membership uses regular files under the selected library's `Stems` directory, keyed by native origin track ID and origin database UUID. Desktop's transient rendering queue is not part of this offline observation. Captured Stems membership tests reconstruct omitted file inputs explicitly. Escaped non-LIKE text follows the captured zero-match outcome of the recovered invalid compiler shape; Desktop's internal error handling is not claimed as observed. NULL predicates preserve the distinction from externally stored empty strings.

`smartlist.rename` requires `uuid` (the stored `listUuid`) and a nonblank `title`. It trims surrounding whitespace and updates only the native title, leaving opaque rules, parent/sibling links and `lastEditTime` unchanged. Same-parent Smartlist title collisions fail with `smartlist_name_conflict`; an absent UUID fails with `smartlist_not_found`. Ordinary playlist titles use a separate namespace. Rule-version restrictions do not block title-only renaming. The operation uses fresh Desktop protection, snapshot and Undo, and returns `{uuid}` without a post-commit database read.

`library.smartlist-repair.preview` accepts no parameters and returns `{plan_token,reconnected,removed,amended_deletes,rows}`. Rows contain `{uuid,name,action,delete_entry_id?}`; actions are `reconnect` or `remove`. Preview changes no collection/history state. It binds consent to the observed native database and retained history, preserving opaque rule data.

`library.smartlist-repair.apply` requires the exact string `plan_token`. Fresh Desktop protection and collection-write scheduling apply. Repair retains immutable original images and durable publication intent before replacing targets. The result adds `applied` and optional `undo_id`. Reconnects and removals that no original deletion owns receive one Undo entry and job `history_id`; undoing it restores those rows as the repair found them, still damaged. Removals owned by an original deletion amend that deletion's Undo instead, and `undo_coverage` does not count them. Repair publication owns this recovery boundary and is excluded from generic safety-backup/history wrapping. A healthy collection returns `applied:false` without enrolling repair storage.

`library.smartlist-repair.recover` accepts no parameters and requires fresh Desktop protection. It validates library identity, all original/staged images and historical database references, and all target states before rolling back an interrupted publication. The result is `{rolled_back,restored_targets}`; absent/completed intent returns false and zero. Changed evidence refuses recovery before the first restore. Original evidence and the recovery marker remain available afterward. Pending repair refuses ordinary history observations and protected mutations; read-only operations never perform recovery automatically.

Ordinary protected collection edits repair saved Smartlist links under their history publisher lock before backup preparation and their own Before snapshot. Undo of the requested edit therefore preserves the preceding repair. Cross-library sync validates its reviewed source projection and destination plan before entering this destination repair boundary. Creation/restoration, explicit repair, and Undo retain their own operation boundaries. The CLI equivalents are `engine-cli library smartlist-repair preview`, `apply --plan-token <token>`, and `recover`, each with optional `--json`.

When an ordinary edit commits a repair, it emits a nonterminal `smartlist_repair` progress event with phase `library.smartlist-repair.apply` and the applied repair result in `result`. The HTTP job also retains that result in optional `smartlist_repair`, independently of the requested operation's `result` and `history_id`. The repair remains reported if subsequent backup preparation or the requested operation fails or is cancelled. Its optional `undo_id` belongs to the reconnect repair, not the requested edit. Healthy/no-change checks emit no repair event and omit the job field. Human and agent CLI output names repaired rows on stderr; `--progress-json` emits the structured event there, while requested-operation JSON stays on stdout.

`PUT /v1/tracks/{id}` accepts a multipart upload with one `artwork` file (PNG, JPEG, or GIF, at most 8 MiB and 40 megapixels) and an optional `metadata` JSON object using the `track.update` fields. The response is an ordinary accepted job with the same desktop guard, snapshot, progress, and undo behavior. Metadata and the artwork link are committed together. The image is center-cropped to a square, stored as a 1400×1400 JPEG cache image and a 256×256 thumbnail, and SHA-1 tracked. Audio files remain untouched. Invalid uploads return `400`; oversized requests return `413`. JSON `track.update` can clear the artwork link with `clear_artwork:true`, or use a server-local image with `artwork_path`. These artwork actions are mutually exclusive.

`GET /v1/tracks/{id}/artwork?size=full` prefers the full cached image, falling back to the thumbnail when unavailable. The default serves the thumbnail.

`GET /v1/tracks/{id}/artwork` serves the linked artwork as PNG, JPEG, WebP, or GIF. It reads inline AlbumArt bytes first, then resolves Engine's `Artwork/` cache from the linked binary or hexadecimal SHA-1 hash, followed by the track's source hash. Cache names use URL-safe base64 or hexadecimal hashes. The identifier can be a local numeric ID or stable track reference. Successful responses use `Cache-Control: private, no-cache` with a strong content-based ETag. Matching `If-None-Match` requests return `304` without image bytes; changed content receives a fresh validator even at the same URL. Missing artwork returns `404`; unsupported image content returns `415`. This endpoint is read-only and does not regenerate artwork or change the library.

### Rekordbox export

Submit `POST /v1/operations/migrate.export` with `{"source":"/path/to/Engine Library","target":"/path/to/rekordbox"}`. Both fields are optional strings: `source` defaults to the server's configured library and `target` defaults to `./rekordbox` relative to the server's working directory. `source` may name any library on the server computer, so a library that is not open exports through an open library's endpoint. The CLI equivalent is `engine-cli migrate export --source <path> --target <path> --json`.

A scope narrows the export. Without one it covers the whole source library: every track and playlist. `playlists` (playlist IDs of the source library) exports the tracks of exactly those playlists; their folders are written emptied so the tree keeps its shape. `tracks` (track IDs) with `name` exports those tracks, in that order, as one playlist named `name`; Smartlists export this way. Playlists and tracks cannot be combined.

Review first with `dry_run:true`. The review is scheduled as a read, writes nothing and runs while other jobs write. It returns `source`, `target`, `xml`, `xml_exists` (applying replaces an existing `rekordbox.xml`), `name`, the source library's regular playlist `playlists` tree (`id`, `title`, `track_count`, `included`, `children`), and `entries`, one per in-scope track with `track_id`, `title`, `artist`, resolved `path`, `size` and `status`: `ready` (copied), `present` (already on the destination; the copy verifies it), `unavailable` (no regular file at the stored path), `no_beat_data` (Engine has no beat data for it; analyze it) or `streaming`. Every in-scope track appears; none is dropped silently. Counts: `track_count`, `playlist_count`, `export_count`, `present_count`, `left_out_count`; bytes: `export_bytes`, `present_bytes`, `copy_bytes`; `free_bytes` is the destination volume's free space, or `null` when it cannot be read. `can_apply` requires something to export and room for `copy_bytes`. Stored paths are used as stored when absolute and resolved from the library folder when relative.

Apply with the review's `plan_token`, which binds the source, target, scope and each in-scope file's path, size and modification time, but not the destination's contents or free space. A changed review refuses with `migrate_export_plan_stale`; an empty export with `migrate_export_nothing`; too little free space with `migrate_export_space`. An apply without a token exports the current plan.

The job runs without a terminal interface and reads current `Database2/m.db` libraries without modifying the source database or audio. It creates no source snapshot or undo history and does not require a desktop mutation check. It copies audio byte-for-byte under target `Contents/`, preserving playlists, cues, and beat grids in target-root `rekordbox.xml`. Target-root `.sync_state.json` records resumable work. Matching-size existing audio is verified by SHA-256 before reuse; interrupted tracks restart from the beginning. Unreferenced target files remain in place.

The result contains absolute `source`, `target`, and `xml` paths, `name`, plus numeric `total` (the tracks the plan exports), `exported` (`copied` plus `existing`), `copied`, `existing`, `failed`, `unavailable` (files that disappeared after review) and `playlists`. `left_out` repeats the review's left-out entries. Optional `failures` contains `{track_id,title,artist,source,error,error_code}` items for failed and vanished tracks. Only tracks copied or verified in that run and still present belong in XML. Failed/cancelled jobs retain completed audio and publish the available subset where possible; rerun to resume and rebuild the full export. Regenerate XML after relocating the target because its file URIs are absolute.

A stopped export can return `resume: {target,remaining,retained,fingerprint}` after saving its partial XML. Start a new review with the original source, target and scope and pass that object as `resume`. The review limits the work to the remaining track IDs and lists the previously exported IDs under `retained`. Apply with the same parameters and the new plan token. Before copying any more audio, apply verifies the retained files; the resulting XML includes those tracks and the tracks reached by the continuation, with the original playlist scope. The fingerprint prevents the stopped receipt from replacing XML that has since changed.

Use the ordinary job status, cancellation, and SSE endpoints. Progress phases include `migrate.read`, `migrate.copy`, and `migrate.xml`; `migrate.export` owns the terminal event, with 100% reserved for successful completion. Copy events carry `metadata: {source,target,track,total_tracks,copied_bytes,total_bytes,exported_bytes,export_bytes}` with absolute paths, a one-based track index, the current file's byte counts and the whole export's. Percentages are monotonic across the whole operation, and events share its stable `job_id` and increasing `sequence`. CLI `--progress-json` emits the same schema on stderr; normal CLI output shows percentages and phases. Copy, resume-state, and XML failures fail the job while retaining any available partial result.

### Library, playlist, and track operations

Duplicate scan (`track.duplicate.list`) and comparison (`track.duplicate.inspect`) tracks include a `playlists` array of current playlist names, including `[]` for tracks outside playlists. Memberships resolve through the track's origin database UUID and origin track ID, matching Engine's persistent identity rather than coincidentally equal local IDs. Duplicate-list and inspect CLI output also includes these memberships. Track IDs can be used with the metadata, audio, and beat-grid endpoints to audition each candidate before merging. Inspect returns an optional `sha256` of the current readable audio file. Duplicate listings include it when resolving cached or scanned fingerprints. Use it to revalidate saved sound comparisons, including replacements at the same path with the same byte size and duration.

`track.list` returns every collection track, including tracks outside playlists, in ascending ID order. Its result is an array using the same track fields as `playlist.inspect`. An empty collection returns `[]`. Track records report `dateAdded` as Unix seconds when the Engine row has a stored timestamp, or `null` when unavailable.

Every collection track object includes `playlistIds`: the numeric IDs of the playlists that directly contain the track, in ascending order without repeats, or `[]` when it belongs to none. Parent folders appear only when the track is also a direct member of them. Memberships resolve through the same origin identity as duplicate `playlists`, and IDs stay unambiguous where nested playlists share titles. The field appears in `track.list`, `track.inspect`, `playlist.inspect` member tracks, `GET /v1/tracks/{id}`, `GET /v1/tracks` and `GET /v1/playlists` batches (by `ids` or `refs`). Each request reads memberships for all its tracks in one query. The `--json` output of `track inspect` and `playlist inspect` carries the same field, for example:

```json
{"id":42,"title":"Night Drive","artist":"Example Artist","ratingStars":4,"albumArtId":17,"playlistIds":[3,12]}
```

The example omits the remaining track fields.

Every collection track object also includes `playCount` and `lastPlayed` from Engine's play history (see [Play history](#play-history)): the number of recorded plays across the listed sessions, and the latest timed play in Unix seconds. Both are `null` when the library has no play history; a track never played reports `playCount:0` and `lastPlayed:null`. They appear wherever `playlistIds` does.

Collection track objects also carry `quality` from the library's rebuildable audio quality verdict cache (`.engine-cli/quality/cache.json`), or `null` when the track has never been checked or its audio file changed since its last check. When present, `quality` holds either the latest Fetch Track verdict (`meets_minimum`, `low_quality_reasons`, `bandwidth_hz`, `min_bandwidth_hz`, optional `bitrate_bps`, `min_bitrate_bps`, `codec`, `duration_seconds`, `peak_dbfs`, `rms_dbfs`, `gain_offset_db`, and `checked_at` in Unix seconds) or a cached per-file read failure (`error_code` and `checked_at`).

Mutation results report what the operation changed, not the changed tracks. Engine never reads a track back after committing a change, so a committed change cannot be reported as failed because a follow-up read failed. Read tracks and their `playlistIds` through the read operations above after the job succeeds. Batch operations return one entry per completed item, in request order, including the entries completed before a failure.

| Operation | Result |
| --- | --- |
| `track.update`, `PUT /v1/tracks/{id}`, `track.grid.update` | `{"track_id":5}` |
| `track.analyze` | `{"tracks":[{"track_id":5,"before":{"bpm":null,"key":null,"grid_bpm":null},"bpm":{"status":"written","bpm":124.0065}}]}`; see track analysis above |
| `track.batch.update` | `{"track_ids":[5],"changed_fields":1,"tracks":[{"track_id":5,"title":"Night Drive","changes":[{"field":"artist","before":"DJ","after":"Various artists"}]}]}`; see collection editing above |
| `track.add` | `[{"track_id":7,"path":"Music/song.mp3","playlist_id":2,"moved":true}]`; `path` is the stored path, `playlist_id` is omitted without `to_playlist`, and `analysis` reports `analyze:true` per track |
| `track.rm` | `[{"track_id":5}]`; with `delete_file:true` each entry adds `file` and the reason a file stayed; see removing tracks with their audio above |
| `track.move` | `{"track_id":5,"path":"moved/song.mp3"}` with the stored path |
| `track.upgrade` | `{"track_id":5,"path":"…","original_path":"…","timing_cleared":false,"reanalysis_required":true}` |
| `track.tags.update`, `track.artwork.embed` | Each file report carries `track_id`, `original_path`, and the tool `result`; `path` is the stored path the collection points to, unchanged by the in-place write |
| `playlist.create` | `{"id":4,"title":"Friday Peak","parentListId":0,"isFolder":false,"track_ids":[1,2]}`; `track_ids` is omitted when created without `tracks` |
| `playlist.track.add`, `playlist.track.rm` | `{"playlist_id":3,"playlist_title":"Peak Time","changed":1,"already_present":0,"failed":0,"items":[{"identifier":"5","playlist_id":3,"track_id":5,"title":"Night Drive","status":"added"}]}`; continues past per-track failures (`status:"failed"` with `error_code` and `error`) and skips creating an undo history entry when `changed` is `0` |
| `playlist.track.move` | `{"from_playlist_id":3,"from_playlist_title":"To Sort","to_playlist_id":2,"to_playlist_title":"Peak Time","changed":1,"already_present":0,"failed":0,"items":[{"identifier":"5","from_playlist_id":3,"to_playlist_id":2,"track_id":5,"title":"Night Drive","status":"moved"}]}`; continues past per-track failures and skips creating an undo history entry when `changed` is `0` |
| `playlist.reorder` (apply) | `{"playlist_id":3,"track_ids":[6,5,7]}`; track IDs follow the resulting saved order |
| `session.import` (apply) | `{"playlist_id":3,"name":"Friday","track_ids":[5,6],"imported_count":2,"duplicate_count":1,"skipped_count":0}` |
| `playlist.import` (apply) | `{"playlist_id":3,"track_ids":[5,6],"imported_count":2,"duplicate_count":1,"skipped_count":0}` |
| `playlist.export` (apply) | `{"playlist_id":3,"path":"/Music/set.m3u8","encoding":"utf-8","path_mode":"absolute","exported_count":2,"skipped_count":0}` |
| `staging.import` | `{"imported":[{"id":"…","track_id":7}],"failed":[]}`; each imported entry carries `analysis` with `analyze:true` |
| `intake.import` | `{"item_id":3,"history_id":"…","track_id":7}`, `{"history_id":"…","items":[{"item_id":3,"history_id":"…","track_id":7}]}` for `ids`, or `{"history_id":"…","imported":[{"id":"…","intake_id":3,"track_id":7}],"left":["…"]}` for mixed `items`, in request order. Each item includes `analysis` when available. Retain the receipt if analysis stops early or later cleanup fails |

Audio requests accept only positive numeric database IDs. Engine resolves the file path from that track's database record; clients cannot supply arbitrary filesystem paths. Missing tracks/files return `404`, unsupported audio file types return `415`, and unavailable libraries return `503`, using structured API errors. These endpoints read the library and stream the original file without changing or re-encoding it. Browser codec support determines which files can play. The normal loopback-host and allowed-origin checks apply to metadata and audio requests.

Cross-origin audio elements must set `crossorigin="anonymous"` so the browser sends its origin. Browser media requests that omit the origin are rejected; ordinary command-line HTTP clients can still read audio.

Successful collection and staged audio responses use `Cache-Control: private, no-cache`: only private clients may cache them, and every reuse must revalidate with the server. `HEAD` returns `Last-Modified` and the complete `Content-Length` without transferring audio. Clients may reuse derived waveform peaks when both validators match; changed or missing validators require fresh analysis. Conditional `GET` requests use native HTTP `If-Modified-Since` handling, including `304` for unchanged files. Collection and staged artwork use content-based ETags and `private, no-cache` as well. Error responses, metadata, and other API data retain `no-store`.

### Undo history and reviewed undo

`library.history` lists entries newest first. Besides `id`, `operation`, `scope`, `created`, `state` (`pending`, `complete`, `failed`, `recovered`), `undo_of` and the snapshot details, an entry carries:

- `summary`, written when the operation completes, from the library before and after it: `tracks` and `playlists` it touched, `added_tracks`, `removed_tracks`, `added_playlists`, `removed_playlists`, `memberships` added or removed, `track_ids` (every changed track's library ID, uncapped, so a track's history can be found), up to 20 `track_names` and `playlist_names`, `fields` (each `{field, value?, uniform?}`: `uniform:true` with `value` when every changed row now holds that value, and without `value` when the field was cleared), `stores` for companion stores it changed (such as `tags`), `files` and `moves`. Field names are Engine's column names; bookkeeping columns such as `lastEditTime` are omitted, and binary columns such as `beatData` or `quickCues` report no value. Entries recorded before summaries existed, and pending entries, have none.
- A Smartlist change includes `summary.smartlist_name` for the selected Smartlist, even when other playlists' links changed. Renames also include `summary.smartlist_old_name`, and an edit that changed the rules includes `summary.smartlist_rules_changed: true`. For removal the name comes from the before snapshot. For conversion it names the source Smartlist.
- `undone_by`: the latest completed entry that undid it, derived on every read. An undo of an undo (Redo) appears as `undone_by` on the undo entry; an entry is live again when the entry that undid it was itself undone.
- `undo_of_ids` on an undo that reversed several records, and `plan_token` on an undo applied from a review.
- `source` and `group_id`, when the write request supplied them.

Every operation whose effect records history (`collection`, `staging`, `filesystem`) lists `history_parameters:["group_id","history_source"]` in the catalog and accepts both as optional strings of at most 200 characters beside its own parameters. `history_source` labels where the change was made, such as the playlist being edited; `group_id` ties the batches of one run together so a client can undo them as one. Neither changes what the operation does.

`library.undo` accepts `library?`, `id?` or `ids?` (not both), `exclude?`, `keep_later?`, `plan_token?`, `force?` and `dry_run?`. Several `ids` undo together, newest first, as one operation with one history entry; they must be completed, not yet undone, must not move the library, and must not change the same file.

1. Submit `dry_run:true` to review. The dry run is a `read`: it writes neither the library nor its history, needs no Desktop check, takes no write slot and can be cancelled. It plans the undo with later changes kept and returns `{records, changes, conflicts, removes, restores, updates, files, moves, stores, database_wide?, blocked, coverage, plan_token}`:
   - `records`: each record undone, newest first, with `id`, `operation`, `created`, `state`, `summary`, `source` and `group_id`.
   - `changes`: one per row the undo changes, with `entity` (a selector `<table>:<key>`), `table`, `action` (`update`, `restore` for a row it brings back, `remove` for a row it deletes), `track_id` and `playlist_id` where they apply, `title`, `playlist` for memberships, and `fields` as `{field, from, to, binary?}` going from the current value to the restored one. Membership reordering is not listed.
   - `removes`, `restores` and `updates`: counts of `tracks`, `playlists` and `memberships`. Undoing an import removes its tracks; a client names that effect before applying.
   - `conflicts`: each later change the undo meets, with `kind` (`row`, `file`, `move` or `database`), the `record` it belongs to, `entity`, `table`, `track_id`, `playlist_id`, `title`, `path` for files, `fields` as `{field, from, to}` from the value the record wrote to the later value the plan encounters, and `later`, the history entry identified as the source of the conflict, when known. A `blocking` conflict (a moved file that changed, or a database-wide change) cannot be kept; `blocked` reports any.
     A collection row conflict can carry `restores` with the net changes to its conflicting fields as `{field, from, to}` from the live value to the value Undo anyway leaves after reversing every selected entry. An empty array means those fields have no net value change. An omitted field means that comparison was unavailable.
   - A file conflict from a tag or cover write can carry `file_tags: {available, changes?}`. Each change is `{field, from, to}`, from the current embedded tag value to the earlier file's value. A null value means the tag is absent on that side. Stream tags use an `Audio stream N · ` prefix. `available:false` means Engine could not compare the tags. Undo anyway restores the whole earlier file, including changes the tag comparison cannot describe.
   - A reviewed file in `files` with `action:"restore"` can also carry `file_tags` for a tag or cover replacement, including Redo of an earlier Undo. It compares the current file to the exact saved file that the plan will restore. `available:true` with no changes means the readable tag values match. The file replacement can still change the cover or audio bytes.
   - `coverage`: `{redo:true, changes}`; the undo records history, so Redo restores what it changes.
   - `plan_token`: binds the records, the exclusions and the current state of every affected database and file.
2. Apply with the same `id` or `ids` and `exclude`, and the `plan_token`. A reviewed apply keeps rows later changes touched, as the review showed. Any later write to an affected database or file refuses it with `undo_plan_stale` before backups or changes; review again. `force:true` overwrites the later changes instead (Undo anyway); it accepts the same token. An apply without a token (a direct undo) refuses conflicts with `undo_conflict` unless `keep_later` or `force` is set.
3. `exclude` lists `entity` selectors to keep as they are now, or `<entity>#<field>` to keep one field. Exclusions apply to the Engine collection database; invalid selectors fail with `400`. Review and apply must use the same exclusions.

While any entry is pending (interrupted), `library.undo` refuses every other undo with `history_recovery_required`, dry runs and `force:true` included, as every other write is refused: recovery restores the pending entry's before-snapshot, so a change recorded after it would be reverted silently. Several `ids` that include a pending entry are refused the same way. Only the newest pending entry's own `id` passes; an older pending entry waits until the newer one is recovered, because recovering the newer one afterwards would put back what the older recovery removed. Its dry run needs no `force`: it reviews the recovery as a read against the library as it is now, with the entry's `state` `pending` in `records`, the changes recovery makes, and a `plan_token`. Recover with the same `id`, `force:true` and that token; an apply without `force` fails with `history_recovery_required`.

`library.undo.status` takes `library?` and the `plan_token` of a reviewed apply whose response was lost. It returns `{state, history_id?}`: `applied` with the undo's history entry, `pending` while it runs or awaits recovery, `failed`, or `not_applied` when no undo applied that token.

### Undo coverage of reviewed writes

Every reviewed write states what one Undo of it does. The dry run of each operation that applies with a `plan_token`, the read that reviews one (`intake.import.review`, `smartlist.convert.preview`, `library.smartlist-repair.preview`), and the result of `track.duplicate.scan`, which has no dry run, carry `undo_coverage`:

```json
{
  "scope": "both",
  "single_record": true,
  "effects": [
    {"kind": "deletes_created_files", "count": 41, "unit": "file"},
    {"kind": "restores_values", "count": 41, "unit": "path"}
  ]
}
```

Each effect is derived from what the write's history entry records, and the counts come from the reviewed plan, so they cover exactly what applying that plan changes. Effects with nothing to count are left out. `kind` names the history mechanism Undo uses:

| `kind` | One Undo | History records |
| --- | --- | --- |
| `restores_values` | Puts back the values the write changed | Database and companion-store snapshots (collection, tags, colors, fingerprints, keep-as-written list) |
| `removes_added` | Removes rows or stored values the write added | The same snapshots |
| `restores_removed` | Brings back rows the write removed, such as tracks, playlists or tag values | The same snapshots |
| `deletes_created_files` | Deletes files the write created | Files registered as created |
| `restores_deleted_files` | Puts deleted files back | Each file's bytes, preserved before deletion |
| `restores_file_contents` | Puts back the bytes of files the write overwrote in place | Each file's bytes, preserved before the write |
| `moves_files_back` | Moves moved or renamed files, or a moved library folder, back | Recorded moves and library relocation |

`unit` is a stable singular noun to pluralize: `track`, `path` (a stored track path), `cover`, `image`, `playlist`, `fingerprint`, `file`, `value`, `tag` (a custom-tag assignment), `category`, `row` (performance data or a prepare list entry of a removed track) or `library`. One kind can appear with several units, for example a sync that removes added tracks and added playlists.

`scope` follows from the effects: `collection` when Undo changes only databases and companion stores, `files` when it changes only files, `both`, or `none` when the plan changes nothing or the write records no history. `single_record` is true when applying the plan records exactly one history entry, so one Undo reverses every listed effect. A client that splits a run into batches sends one request per batch and gets one history entry per batch; each batch's `undo_coverage` counts that batch only. Tie the batches together with `group_id` and undo them with one `library.undo` that lists every entry in `ids`.

| Operation | `scope` | Effects |
| --- | --- | --- |
| `track.batch.update`, `track.metadata.lookup-apply`, `library.refresh`, `track.color.batch-update`, `track.custom-tags.batch-update`, `track.analyze` | `collection` | `restores_values` track |
| `track.batch.find-replace`, `track.batch.capitalize`, `track.batch.transform`, `track.genre.merge` | `collection` | `restores_values` track; `restores_values` value for keep-as-written spellings added or removed |
| `track.relocate` | `collection` | `restores_values` path; files are not moved |
| `track.move` | `both` | `moves_files_back` file; `restores_values` path |
| `track.rm` (reviewed with `delete_file`) | `both` | `restores_removed` track; `restores_deleted_files` file |
| `track.tags.edit` | any | `restores_file_contents` file; `restores_values` track for values taken into track info |
| `track.artwork.write` | `files` or `both` | `restores_file_contents` file; for collection tracks, `restores_values` cover where one is replaced and `removes_added` cover where there was none |
| `track.artwork.import`, `track.artwork.apply-album` | `collection` | `restores_values` cover for replaced covers; `removes_added` cover for tracks that had none |
| `track.artwork.normalize` | `collection`, `files` or `both` | `restores_values` cover for stored covers; `restores_file_contents` file for cached images |
| `library.prune` | `collection`, `files` or `both` | `restores_removed` image; `restores_removed` row; `restores_deleted_files` file for cached images |
| `library.tag-copies.repair` | `both` | `restores_deleted_files` file (each copy and older copy); `restores_file_contents` file (an original the copy replaced); `deletes_created_files` file (a copy saved under a free original name); `restores_values` path |
| `library.media.aggregate` | `both` | Copy: `deletes_created_files` file. Move: `moves_files_back` file, or `restores_deleted_files` file when an identical copy was already in place. Both: `restores_values` path |
| `library.move` | `both` | `moves_files_back` library; `restores_values` path |
| `library.delete` | `collection` or `both` | `restores_removed` library; `restores_deleted_files` file for deleted artwork and media |
| `library.restore` | `collection` or `both` | `restores_values` library; `restores_file_contents` file for artwork the backup replaces |
| `library.sync` (destination) | any | `removes_added`, `restores_values` and `restores_removed` for tracks and playlists; `deletes_created_files` file for copied media and artwork; `restores_deleted_files` file for media a mirror deletes |
| `playlist.rm` | `collection` | `restores_removed` playlist, counting every descendant of a removed folder |
| `playlist.import`, `session.import`, `smartlist.convert` | `collection` | `removes_added` playlist |
| `migrate.import` | `collection` | `removes_added` track for new tracks; `removes_added` playlist for the new root and every playlist under it |
| `playlist.reorder` | `collection` | `restores_values` playlist |
| `library.smartlist-repair.apply` | `collection` | `restores_values` playlist (reconnected); `restores_removed` playlist (removed) |
| `tag.value.delete`, `tag.category.delete` | `collection` | `restores_removed` category (category deletion); `restores_removed` value; `restores_values` track |
| `tag.value.merge` | `collection` | `restores_removed` value; `restores_values` track |
| `tag.reconcile` | `collection` | `restores_removed` tag |
| `track.color.reconcile` | `collection` | `restores_removed` value |
| `intake.import` | `both` | `removes_added` track and playlist; `deletes_created_files` file (the library copies); `restores_deleted_files` file (the staged items) |
| `track.upgrade` | `both` | Same name: `restores_file_contents` file. New extension: `deletes_created_files` and `restores_deleted_files` file. Both: `restores_values` track |
| `track.duplicate.merge` | `collection` | `restores_removed` track; `restores_values` track for each kept track |
| `track.duplicate.scan` | `collection` or `none` | `removes_added` fingerprint for new audio; `restores_values` fingerprint for fingerprints of an older profile it replaced |
| `playlist.export`, `migrate.export` | `none` | None: exports write outside the library and record no history |

`track.duplicate.merge` keeps its own `undo_coverage` fields beside the shared ones: `automatic_backup`, `single_undo_record`, `files_remain_on_disk` and `group_count`. `track.duplicate.scan` stores fingerprints by audio content and keeps the ones it already had, so its Undo removes only the fingerprints that scan added; a scan that adds none states `scope:"none"`. `track.analyze` reports `undo_coverage` on its review only, not on the applied result that shares its type; reads of audio duplicates that store nothing report none.

`library.undo` reports `coverage` (Redo) instead, described above. `mix.fetch` applies a `plan_token` from a tracklist read and reports no `undo_coverage`, because the number of files it fetches is known only after it searches each source. `track.tags.update` and `tag.playlist.create` accept `dry_run` without a plan token and report none either.

### Labelled backups and restore review

`library.backup` accepts `out_dir?`, `label?` (at most 120 characters, no control characters) and `reason?`. It writes a `backup.json` record into the backup with its label, reason, `kind` (`manual`) and creation time, and, for a person's backup, `history_head`: the newest history entry when it was taken. Engine's automatic backup before each write records `kind: "automatic"` and is placed by time. Cancelling stops the backup without publishing a partial folder.

`library.backups` accepts `out_dir?` and returns `{backups, kept_audio}`. `backups` lists every backup newest first, each with `path`, `name`, `timestamp`, `dbFiles`, `artFiles`, `sizeBytes`, `label`, `reason`, `kind` (empty for backups written before records existed), `history_head`, `precedes` (for an automatic backup, the history entry recorded within two minutes after it: the change it was taken before) and `readable` (whether it holds a database a restore could use). `kept_audio` is `{files, bytes}`: the audio copies Engine's history store keeps so Undo can put them back, such as originals rewritten by tag writes or removed with their tracks, each stored copy counted once.

`library.restore` accepts `path`, `dry_run?` and `plan_token?`.

1. Submit `dry_run:true` to review. The dry run is a read: it changes nothing and needs no Desktop check. It returns `{backup, contents, rolls_back, keeps_artwork, removes_stores, audio_unchanged, undoable, plan_token}`: the backup as `library.backups` lists it; `contents` as `{databases, artwork_files, stores}`; `rolls_back`, the history entries recorded after the backup, newest first, each with `id`, `operation`, `created`, `state` and `summary`; `keeps_artwork`, the artwork files the library has now that the backup lacks, which restore leaves in place; `removes_stores`, companion stores the library has now that the backup records as absent, which restore removes; `audio_unchanged: true`, since restore never changes audio files; and `undoable: true`, since the restore records history.
2. Apply with the same `path` and the `plan_token`. The token binds the backup's files, the library's history and its companion stores; if any changed, the restore fails with `restore_plan_stale` before Engine's automatic backup or any change. A restore without a token runs as before.

An unreadable or missing backup fails the review and the restore with `backup_unavailable`.

### Bounded PCM generations

`POST /v1/tracks/{id}/pcm`, `POST /v1/staging/{id}/pcm`, and `POST /v1/upgrades/{token}/pcm` prepare local audio for frame-addressed playback. The same routes are available under the selected `/v1/libraries/{library}` prefix. The body names a `sample_rate` of `48000` or `44100` and optionally a `format`, with `Content-Type: application/json`; additional fields are rejected. `format` is the sample format its windows are returned in: `f32le` (the default) or `s16le`, which needs half the bytes and suits a slow connection. Clients cannot supply media paths or decoder arguments. The collection read barrier covers source resolution and opening a regular file, then releases before native decoding. Unix opens initially use native nonblocking flags so a FIFO cannot wait for a writer while holding that barrier; regular-file validation and restoring blocking mode operate on the retained descriptor. Staged opens retain the native root's path confinement. Preparing PCM does not modify the collection or create history.

Successful creation returns `201`, a library-scoped `Location`, and:

```json
{"id":"opaque generation ID","sample_rate":48000,"channels":2,"format":"f32le","length_frames":null,"max_window_frames":96000}
```

`GET /v1/pcm/{id}` returns current metadata. Generation IDs belong to their originating library; accessing or deleting them through another library returns `404`. A generation retains its opened file and observes its identity, size, and modification time before and after reads. An observed replacement or mutation invalidates it. This observation is not an immutable-file guarantee against external applications, and requests do not hash or decode the complete source.

`GET /v1/pcm/{id}/windows?start_frame=0&frame_count=96000` returns interleaved stereo little-endian PCM in the generation's format (`application/octet-stream`): float32 at eight bytes per frame for `f32le`, or signed 16-bit at four bytes per frame for `s16le`. 16-bit samples are rounded from the same decoded float samples, with full scale at ±32767, and samples past full scale clip. Both query parameters are required integers, appear once, and are the only accepted query parameters. `start_frame` is nonnegative; `frame_count` is from 1 through 96000. The response exposes `X-PCM-Generation`, `X-PCM-Sample-Rate`, `X-PCM-Channels`, `X-PCM-Start-Frame`, `X-PCM-Frame-Count`, and `X-PCM-Length-Frames`. A successful end-of-source read can return fewer frames, including zero. The length header is `unknown` until an authoritative end is observed, then contains the exclusive frame end. JSON metadata uses `null` for the same unknown state. Approximate track/container duration is never substituted for this value.

Frame zero follows the native presented audio timeline, including container priming, discard, edit metadata, and resampler flush. Decoding uses fixed two-second pages with native seek warmup and a fixed resampler. Overlapping requests slice the same page realization; codecs with stochastic content are not promised byte identity to a separate whole-track decode. Page regeneration uses the same anchor and filter settings. Native packet timestamps and sample counts must be contiguous and unambiguous. Discontinuous presentations fail instead of silently closing gaps or inventing samples.

Metadata probes stop at either six seconds of emitted samples or 256 output packets, with a 64 KiB metadata bound. Hitting either cap is inconclusive, not EOF. An entirely empty far seek also does not prove the source end: it returns `416 pcm_extent_unknown`; read an earlier window to discover a nonempty tail. No track-duration cap or whole-prefix audio decode is used. Native container seeking can still scan compressed input when its format lacks a usable index.

The server shares eight open generations, two concurrent decoder owners, and a 32 MiB least-recently-used page cache across libraries. Admission returns `503 pcm_busy` instead of queuing without bounds. Idle generations expire after two minutes, checked once per minute. `DELETE /v1/pcm/{id}` cancels and joins active decoding, closes the retained file, and returns `204`; server shutdown performs the same cleanup. Every started native child is waited for, including cancellation and output-budget failures. FFmpeg receives only the retained regular-file descriptor through the `fd` input protocol; nested filesystem and network protocols are excluded. A build supporting this protocol and the declared native filters/codecs is required. The CI matrix runs real native decoding and the HTTP handoff on Linux, macOS, and Windows; qualification depends on each platform's result, and a local run qualifies only its own platform.

PCM failures use safe structured codes: `pcm_invalid_request` (`400`), `pcm_generation_unavailable` (`404`), `pcm_source_changed` (`409`), `pcm_busy`, `pcm_unavailable`, and `pcm_decoder_unavailable` (`503`), `pcm_timeline_unsupported` and `pcm_decode_failed` (`422`), `pcm_extent_unknown` (`416`), and `pcm_cancelled` (`408`). Native diagnostics are never returned. Existing library, track, staged-media, loopback-host, and browser-origin checks also apply.

### Track waveform levels

`GET /v1/tracks/{id}/waveform` measures a track's audio and returns the levels Engine DJ's own waveform is drawn from, so a client can draw it without downloading the audio. The body (`application/octet-stream`) holds three little-endian float32 values per block: the block's RMS level in the low, mid and high band, from 0 to 1. `X-Waveform-Sample-Rate` (`44100`) and `X-Waveform-Block-Frames` (`420`) give a block's length, 105 blocks a second, and `X-Waveform-Frames` the decoded length. Six minutes of audio take about 450 KB. A block whose level passes full scale in any band is zero in all three, and a final partial block is left out, as in Engine DJ. The levels equal the ones Engine UI measures in the browser bit for bit when both decode the same samples.

The `ETag` changes when the file's size or modification time changes or the measurement itself does; `HEAD` returns it without decoding. A file that changes while it is measured is returned without one. The whole file is decoded once per `GET`; one measurement runs at a time and later ones wait, and it never takes one of the two playback decoders. Closing the request stops the decode. Nothing is stored and the collection does not change. Failures use the PCM codes above, and `audio_unavailable` when the file cannot be opened. A browser grant can read it for its library.

Fields marked `?` are optional. Playlist identifiers are positive numeric IDs encoded as strings. Track identifiers are numeric IDs encoded as strings or exact stored paths. Names, titles, basenames, and path-prefix matches are not selectors. Creation requests still specify the new entity's display name. The live operation catalog is the authoritative list of accepted parameters.

| Operation | JSON parameters |
| --- | --- |
| `migrate.export` | `source?`, `target?`, `playlists?`, `tracks?`, `name?`, `dry_run?`, `plan_token?`, `resume?`; defaults to configured library, `./rekordbox` and the whole library; see Rekordbox export |
| `migrate.import` | `path`, `name`, `parent?`, `unique_name?`, `missing_media?`, `conflicts?`, `ambiguous?`, `allow_unsupported?`, `dry_run?`, `plan_token?`; see the reviewed Rekordbox import contract below |
| `library.verify` | `{}`; returns health counts, per-issue metadata (`volume`, `folderPrefix`, `trackTitle`, `trackArtist`, `playlistTitle`, `playlistParent`), external media/unused artwork/non-square/fingerprint/smartlist summary counts, `leftoverRowCount` (performance data and prepare list rows of removed tracks, removed by `library.prune`; they do not make a library unhealthy), and ignores non-empty playlist folders |
| `library.refresh` | `identifiers?`, `playlist?`, `policy?` (`fill_empty` or `replace`), `replace_fields?`, `exclude?` (`[{track_id, field}]`), `dry_run?`, `plan_token?`; stale token fails with `refresh_plan_stale` |
| `library.prune` | `exclude?`, `dry_run?`, `plan_token?`; dry run lists every unused DB row and cache image with byte sizes and thumbnail previews (`kind` `db_row` or `cache_file`), and every `PerformanceData` and `PreparelistEntity` row whose track no longer exists (`kind` `performance_data` or `prepare_entry`, with `track_id`); IDs from any kind can be excluded; the result counts `deletedDbRows`, `deletedDiskFiles`, `deletedPerformanceRows` and `deletedPrepareRows`; stale token fails with `prune_plan_stale` |
| `library.sync` | `source`, `destination`, `scope`, `playlist_map?`, `dry_run?`, `mirror?`, `conflict?`, `conflict_choices?`, `exclude?`, `media?`, `plan_token?` |
| `library.sync.recent` | `source?`, `destination?`, `limit?` |
| `library.backup` | `out_dir?`, `label?`, `reason?`; see labelled backups and restore review |
| `library.backups` | `out_dir?`; returns `{backups, kept_audio}` |
| `library.fixture.capture` | `before`, `after`, `out_dir` |
| `library.discover` | `paths?` (array; omitted or empty uses automatic locations) |
| `library.restore` | `path`, `dry_run?`, `plan_token?`; see labelled backups and restore review |
| `library.history` | `library?`; defaults to the server's configured library; see undo history and reviewed undo |
| `library.undo` | `library?`, `id?` or `ids?`, `exclude?`, `keep_later?`, `plan_token?`, `force?`, `dry_run?`; omitted IDs select the latest in that library. A non-forced, unreviewed undo that a later change conflicts with fails with `undo_conflict` and changes nothing. While an entry is pending, every undo but the newest pending entry's review and forced recovery fails with `history_recovery_required`; see undo history and reviewed undo |
| `library.undo.status` | `library?`, `plan_token` |
| `playlist.list` | `{}` |
| `playlist.tree` | `{}`; see the playlist tree below |
| `playlist.inspect`, `track.inspect` | Either `ids` (array of 1–500 positive numeric IDs) or `refs` (array of stable references) |
| `system.check` | `checks?` (array; omitted or empty runs all supported checks) |
| `system.volumes` | `{}`; returns `{volumes:[{path,name,removable,free_bytes}]}`: attached drives first by name, then the system volume; `free_bytes` is `null` when unreadable. macOS lists `/` and drives under `/Volumes`, Linux `/` and drives under `/media`, `/run/media` and `/mnt`, Windows fixed and removable drive letters with their labels |
| `playlist.create` | `name`, `parent?`, `folder?`, `tracks?` (1–500 ordered track selectors, disallowed with `folder:true`) |
| `playlist.import` | `path`, `name`, `parent?`, `unique_name?`, `encoding?`, `skip_missing?`, `dry_run?`, `plan_token?`; see the reviewed import contract below |
| `playlist.export` | `identifier` and `path`, or `folder` with `identifiers?`, `tracks?`, `name?`, `source?` and `resume_names?`; `encoding?`, `path_mode?`, `skip_unavailable?`, `dry_run?`, `plan_token?`; see the reviewed export contract below |
| `session.list` | `{}`; see play history below |
| `session.inspect` | `session` (positive numeric session ID) |
| `session.import` | `session`, `name?`, `parent?`, `plays?`, `skip_missing?`, `dry_run?`, `plan_token?`; see play history below |
| `playlist.rename` | `identifier`, `title` |
| `smartlist.rename` | `uuid`, `title` |
| `smartlist.rm` | `uuid` |
| `smartlist.move` | `uuid`, `to`, `before` |
| `smartlist.convert` | `uuid`, `plan_token`, optional `title` and `parent_id` |
| `playlist.rm` | `identifier` or `identifiers`, `exclude?`, `force?`, `dry_run?`, `plan_token?`; batch dry run reviews empty leaf playlists and apply deletes them atomically under one snapshot and undo record (`playlist_remove_plan_stale` on stale token) |
| `playlist.move` | `identifier`, `to?`, `before?`; omitted destination moves to root; `before` is a destination sibling playlist identifier or `smart:<UUID>`, omitted appends after all ordinary and Smartlist siblings |
| `playlist.track.add`, `playlist.track.rm` | `playlist`, `tracks` array |
| `playlist.track.move` | `from`, `to`, `tracks` array |
| `playlist.reorder` | `playlist`, `rows` array, `drop`; optional `view` array, `descending`, `dry_run`, `plan_token`; see reviewed track ordering below |
| `track.add` | `paths` array, `to_playlist?`, `move?`, `analyze?`, `bpm_range?` |
| `track.analyze` | `identifiers` (1–500), at least one of `bpm`, `key`, `grid`, plus `missing_only?`, `bpm_range?`, `dry_run?`, `compute?`, `review_id?`, `exclude?`, `plan_token?`; see track analysis above |
| `track.analysis.status` | none; returns `{"track_id","bpm","key","grid","grid_locked"}` for every track in the library |
| `track.grid.update` | `identifier`, `anchors`; see beat-grid edits above |
| `track.list` | `{}` |
| `track.update` | `identifier`, plus at least one metadata field; see collection editing above |
| `track.batch.update` | `identifiers` (1–500), plus at least one metadata or artwork change; see collection editing above |
| `track.rm` | `tracks` array, `delete_file?`, `dry_run?`, `plan_token?`; see removing tracks with their audio above |
| `track.move` | `identifier`, `destination`, `dry_run?`, `plan_token?`; see reviewed track moves below |
| `library.folders` | `path?`; the folders a track's audio may move into |
| `track.artwork.import` | `identifiers` (1–200), `dry_run?`, `plan_token?`; library covers from each file's embedded art |
| `track.artwork.write` | Review with `identifiers` (1–200), `artwork_image`, `shape`, `dry_run:true`; apply with only `plan_token` |
| `track.artwork.apply-album` | `source_id`, `dry_run?`, `plan_token?` |
| `track.relocate` | `from` and `to`, or `search_root`, plus `identifiers?`, `exclude?`, `include?`, `dry_run?`, `plan_token?`; dry run checks existence and byte size (`found`, `not_found`, `size_differs`, `ambiguous`); stale token fails with `relocate_plan_stale`, unavailable search folder fails with `search_root_unavailable` |
| `track.upgrade` | `identifier`, `query?`, `keep_timing?`, `clear_timing?`, acquisition options, `selection_token?`, `candidate_url?`; `dry_run:true` prepares a selected source or `staging_id`; apply with `plan_token`; see upgrade workflow above |
| `track.artwork.normalize` | `exclude?`, `dry_run?`, `plan_token?`; dry run lists every non-square cover with dimensions and before/after thumbnail previews; stale token fails with `artwork_normalize_plan_stale` |
| `track.duplicate.list` | `type?`: `all` (default), `metadata`, `filename-len`, or `audio`; returns match method, cached audio verification/alignment offsets, same-length flags, best-copy recommendations, and enriched candidate facts |
| `track.duplicate.inspect` | Either `ids` array of positive integers or `refs` array of stable references |
| `track.duplicate.merge` | Single group (`keep`, `remove`, `performance_from?`, `color?`) or batch `groups` (up to 200), optional `exclude`, `dry_run` (bound as a read returning per-group effects, blockers, undo coverage, and `plan_token`), and `plan_token` for atomic single-transaction reviewed apply |

Upgrade timing options are mutually exclusive. When saved cues, loops, or beat grids exist, choose whether to keep or clear them. Upgrades retain the original audio and curated metadata. The one-step request keeps the original on disk and reviewed apply keeps it in Undo history. Analyze the replacement with `track.analyze` or in Engine DJ.

HTTP validation errors use `{ "error": { "code": "...", "message": "..." } }`. Failures after acceptance appear in job status and terminal events; a successful submission alone does not mean the operation succeeded.

### Reviewed Rekordbox XML import

`migrate.import` reads a server-local Rekordbox XML document and creates a new named playlist root in the selected Engine library. It never replaces an existing root, relocates source audio, or changes reused Engine tracks. Submit `path`, `name` and `dry_run:true` first. The preview remains available while Engine DJ Desktop is running and creates no snapshot, history or import companion.

The preview returns the exact source `document_id`; `name`, the exact name the new root takes, with the `requested_name` and numeric `parent_id` (zero for the top level); original-order `entries` with `source_id`, `path`, the source `title` and `artist` when the XML names them, `status` and optional matched `track_id`; the proposed recursive `playlists`; source-only `warnings`; and `new_count`, `reuse_count`, `retained_count`, `missing_count`, `conflict_count` (ambiguous records) and `stale_count` (saved mappings that no longer resolve, which always block). `assigned_marker_color` discloses the neutral white used for supported cue/loop records whose supported XML representation has no color. Unsupported fields remain in the exact original XML archive rather than being silently discarded or invented as native data. Preview `can_apply` and `plan_token` describe the current plan; a token alone does not make a blocked plan applicable.

`missing_media` defaults to `"reject"`; `"skip"` explicitly omits reviewed unavailable sources. `conflicts` defaults to `"reject"`; `"reuse"` explicitly retains an existing matching Engine track and its metadata/performance. Source records that resolve ambiguously, to media another record also names or that more than one Engine track holds, are conflicts; `ambiguous` defaults to `"reject"`, and `"skip"` explicitly omits them from the import and its playlists. `allow_unsupported:true` explicitly accepts the disclosed source-only warnings. An exact document already completely mapped to extant native origins is blocked. A partial import discloses retained mappings, unavailable sources and its new root/hierarchy; it does not silently create a duplicate tree or treat stale origins as complete.

Apply the same options with `dry_run:false` and the preview's `plan_token`. Before snapshots/history, the server prepares and validates the XML, native destination and actual media extents outside the write transaction, and obtains the fresh Desktop mutation check. It revalidates captured physical file identity, size/time and exact XML bytes at application, including after acquiring the native transaction. Changed observations or consent are refused. Supported new-track metadata and performance data, source order and memberships are written in one transaction. The original XML plus document-local selector to native-origin mappings are enrolled in `.engine-cli/imports.db`, participating in backup, restore, Undo, library transfer and sync. A failure publishing that companion after the Engine commit retains pending recovery history; never interpret it as a successful import or retry blindly.

A successful apply returns only `document_id`, positive `root_id`, the created root's `name`, `created_count`, `reused_count` (including retained mappings) and `skipped_count`, projected from committed changes. The collection history entry records `summary.imported_playlist` from the created root and reverses the native changes and source evidence. Preview uses the concurrent collection-read barrier; apply uses the existing serialized collection-write barrier and one automatic safety snapshot unless `--no-backup` was explicitly selected.

```sh
engine-cli migrate import /Music/rekordbox.xml --name "Reviewed Rekordbox" --dry-run
engine-cli migrate import /Music/rekordbox.xml --name "Reviewed Rekordbox" --plan-token <reviewed-token>
```

Both commands support `--json`; human output lists source dispositions, proposed hierarchy and source-only warnings. Request and job failures carry stable codes; diagnostic messages are not browser display text.

### Reviewed playlist track ordering

`playlist.reorder` moves selected displayed rows to an insertion gap within one playlist's direct saved memberships. It preserves membership identities, hidden memberships and unresolved origin references. It does not change track metadata, playlist membership counts, other playlists or child playlists. Malformed or ambiguous saved membership chains are refused.

1. Submit `playlist` (numeric ID or opaque playlist reference), `rows` (selected zero-based displayed row indexes), `drop` (the insertion gap before a displayed row, or the displayed row count for the final gap), and `dry_run:true` through the selected library's operation endpoint. Omitted or `null` `view` uses every resolved track in saved order. To reorder a filtered view, supply `view` as the displayed library-local track IDs, in saved order. With `descending:true`, supply the reversed saved-order view; the resulting saved order still uses the native ascending direction. An explicit empty view, duplicated or out-of-range selection, unknown track, or view in an unrelated sort order is invalid.
2. Review `playlist_id`, the complete resulting resolved `track_ids` in saved order, `can_apply`, and `plan_token`. Hidden and unresolved memberships remain in the native chain, but unresolved memberships have no selectable library-local track ID and do not appear in `track_ids`. The preview is a collection read, works while Desktop is running, and creates no snapshot or history record. A move that leaves the order unchanged returns `can_apply:false`.
3. Apply the same playlist, view, rows, gap and direction with `dry_run:false` and the returned `plan_token`, only when `can_apply:true`. The token binds the library's location and identity, playlist metadata, complete membership identities and links, and move intent. Missing or stale review tokens and unchanged moves are rejected before Desktop checks, snapshots and history creation. Apply repeats validation in its transaction, updates only changed links and the target playlist timestamp, and returns `playlist_id` and `track_ids` held before commit. Fresh Desktop protection, one safety snapshot and one undo record cover the change. Undo restores the saved order while preserving later unrelated track metadata edits.

The CLI uses the same operation and review token:

```sh
engine-cli playlist reorder 3 --rows 0,2 --drop 5 --dry-run
engine-cli playlist reorder 3 --rows 0,2 --drop 5 --plan-token <reviewed-token>
```

`--rows` and `--view` accept comma-separated integers and repeated flags. Include the identical `--view` and `--descending` options in both commands when applicable. `--rows` and `--drop` are required; gap zero is valid. Human output prints the proposed or saved order, and preview output includes the token and whether the move can apply. `AGENT=1` emits compact labelled values; `--json` emits the structured HTTP plan or result. Progress and the successful apply's undo operation ID go to stderr.

### Reviewed M3U/M3U8 import

`playlist.import` creates a new playlist from tracks already registered in the selected library. It never acquires audio, changes track metadata, or appends to or replaces an existing playlist. Submit through that library's operation endpoint. `path` refers to a file on the server computer; `name` is the new playlist name, and optional `parent` accepts a numeric playlist ID or an opaque playlist reference. An existing sibling with the same name blocks creation unless `unique_name:true` asks for the first free `"Name (N)"` instead.

1. Submit `dry_run:true` with `path`, `name`, and the intended options. The preview is a collection read and remains available while Engine DJ Desktop is running. It creates no snapshot or undo record.
2. Review `entries`, in source order. Each contains its one-based `line`, resolved absolute `path`, `status`, and a `track_id` when matched. Status is `matched`, `duplicate`, `missing` (unavailable or non-regular media), `unregistered` (no collection path match), or `ambiguous` (multiple matches). `track_ids` preserves the first occurrence of each matched track; repeated entries are omitted. `duplicate_count` and `unresolved_count` describe the omissions. Unresolved entries block application unless explicitly reviewed with `skip_missing:true`; zero matched tracks always blocks application.
3. Apply the same options with `dry_run:false` and the returned `plan_token`, only when `can_apply:true`. The token binds the source bytes, options, library identity/location, and resolved track identities. Changed evidence requires a new preview. Validation runs before Desktop checks, snapshots, and history, then repeats within the apply transaction. Normal fresh Desktop protection, one safety snapshot, and one undo record cover the new playlist and its ordered memberships. Undo removes the imported playlist without deleting audio or reverting unrelated later track edits.

The preview also returns `path`, `name` (the exact name the playlist takes), `requested_name`, numeric `parent_id` (zero for root), effective `encoding`, `skip_missing`, and `plan_token`; the token binds the resolved name, so a name taken after review refuses as stale. Apply returns only the new `playlist_id`, its `name`, ordered `track_ids`, `imported_count`, `duplicate_count`, and `skipped_count`. Consumers re-read playlists after success; a failed refresh must not resubmit the import.

UTF-8 is the default; UTF-8 BOM and CRLF are supported. `.m3u8` requires UTF-8. `.m3u` additionally accepts explicit `encoding:"windows-1252"` or `"iso-8859-1"`; decoding is never guessed. Blank lines and comments, including `#EXTINF`, do not create entries. Local absolute paths, paths relative to the playlist file, and absolute local `file:` URIs (empty host or `localhost`, case-insensitive scheme) are supported. Prefix a relative POSIX filename containing a colon with `./` to distinguish it from a URI scheme. Matching uses cleaned exact stored paths, not filenames, titles, symlink aliases, or remote URLs. Windows drive paths and separators require a Windows server. HLS `#EXT-X-` directives, remote or opaque URI schemes, URI queries/fragments, control characters, files over 10 MiB, lines of 64 KiB or more, and more than 10,000 media entries are rejected.

The CLI shares this contract:

```sh
engine-cli playlist import /Music/set.m3u8 --name "Reviewed set" --dry-run
engine-cli playlist import /Music/set.m3u8 --name "Reviewed set" --plan-token <reviewed-token>
```

If unresolved entries are intentionally omitted, include `--skip-missing` in both the reviewed and applied commands. `--encoding` and `--parent` likewise remain unchanged. Human output lists the review and counts; `--json` emits the same structured plan or apply result as HTTP.

### Reviewed M3U/M3U8 export

`playlist.export` creates a new server-local playlist file from the selected playlist’s direct memberships. It follows Engine’s saved membership links, including distinct origin identities that resolve to the same media path. It does not recurse through child playlists, change the source collection, copy audio, or provide a playlist-order editor. Malformed, branching, dangling, cyclic, or ambiguous membership links fail rather than producing a partial or reordered export.

1. Submit `identifier` (numeric ID or opaque playlist reference), a destination `path` in an existing server folder (relative destinations resolve against the server working directory), and `dry_run:true`. Review the returned ordered `entries`, each with `entity_id`, optional resolved `track_id`, output `path`, display `title`, integer-second `duration`, and `status` of `ready` or `unavailable`. No destination is created. Missing, nonregular, streaming, unavailable, or unresolved-origin media is unavailable; application is blocked unless reviewed with `skip_unavailable:true`. The preview explicitly counts every omission; an empty playlist or explicitly all-skipped export produces a header-only file.
2. Apply identical options with `dry_run:false` and the returned `plan_token`, only when `can_apply:true`. The token binds the source library identity/location, destination/options, complete ordered origin memberships, metadata, media availability, and serialized bytes. Changed evidence requires a new review. Existing files, directories, and symbolic links—including dangling links—are refused. There is no overwrite option.
3. Read the completed result’s `playlist_id`, `path`, effective `encoding`, `path_mode`, `exported_count`, and `skipped_count`. No collection refresh or automatic resubmission is required. A failed or unreadable response requires inspection of the destination before another attempt.

The preview also returns `playlist_title`, `skip_unavailable`, `unavailable_count`, `can_apply`, and `plan_token`. Output uses extended M3U headers and metadata. UTF-8 is the default and the only encoding accepted for `.m3u8`; `.m3u` additionally accepts explicit `windows-1252` or `iso-8859-1`. Encoding is strict, without replacement characters. Metadata line breaks are flattened; invalid or ambiguous path lines are rejected. The default `path_mode:"absolute"` writes absolute server media paths; `"relative"` writes paths relative to the destination folder with forward slashes and an explicit `./` prefix when needed to distinguish comments or URI schemes. Relative paths cannot cross Windows volumes. POSIX filenames containing literal backslashes, control characters, invalid UTF-8, or surrounding whitespace are rejected. Moving a relative export without its media layout breaks its references.

A folder export writes several files under one review. Submit `folder`, an existing server folder, instead of `identifier` and `path`, with `identifiers` (one file per listed playlist), `tracks` with `name` (one file of those tracks in that order, as for a selection or a Smartlist), or neither (one file per playlist that has tracks). `source` names another library folder on this computer, opened read-only, so a library that is not open exports through an open library's endpoint. Each file is named after its playlist (`.m3u8`, or `.m3u` with another encoding), with characters a file name cannot hold replaced by `-`; a name that exists in the folder or is taken by another file of the export becomes `"Name (N)"`, so nothing is replaced. The preview returns `source`, `folder`, `encoding`, `path_mode`, `skip_unavailable`, the source library's regular playlist `playlists` tree (`id`, `title`, `track_count`, `included`, `children`), `files` (each with `playlist_id`, `title`, the final `name`, the `requested_name`, `path`, `entries`, `exported_count` and `unavailable_count`), `file_count`, `exported_count`, `unavailable_count`, `can_apply` (something to export, and unavailable media skipped or absent) and `plan_token`. Without `path_mode` a folder export writes relative paths when every available track sits on the folder's volume and absolute paths otherwise, with `path_mode_reason` `same_volume` or `other_volume`. Apply returns `folder`, `files` (one single-file result each), `file_count`, `exported_count` and `skipped_count`; a failure keeps the files already written and returns them with the error.

Folder exports report a `playlist.export` progress item after each file is saved. Folder results include the resolved `source`, `encoding`, `path_mode` and `skip_unavailable`. On cancellation they also include `remaining_names` and either `remaining_playlists` (IDs of unwritten playlist files) or `remaining_track_list:true` (the original track IDs and name). Continue through a new review with those inputs, the same destination and resolved options, and `remaining_names` as `resume_names`. The names must still match the reviewed filenames, which prevents a replay from creating extra copies with numbered suffixes.

Export retains catalog effect `read` because it never modifies Engine data. Preview uses the collection read barrier; application also enters the shared write scheduler for its output file. Both remain available while Desktop is running and create no snapshot, history record, or undo entry. Native exclusive creation through an open destination directory supports filesystems such as FAT/exFAT without hard-link publication. The new file can be visible while being written; a successful response follows writing, syncing, and closing. Failures and cancellation attempt to remove only the created file when its identity still matches. Cleanup is best-effort and cannot guarantee rollback if the destination is concurrently changed.

The CLI shares the same review and application:

```sh
engine-cli playlist export 3 --path /Music/set.m3u8 --dry-run
engine-cli playlist export 3 --path /Music/set.m3u8 --plan-token <reviewed-token>
engine-cli playlist export --folder /Volumes/DJ_USB/Playlists --identifiers 3,4 --dry-run
```

Keep `--encoding`, `--path-mode`, and `--skip-unavailable` identical between review and apply. Human output lists ordered review entries and counts; `--json` emits the structured HTTP plan or result.

## Smart playlist removal

`smartlist.rm` removes one saved Smartlist definition by `uuid` through the collection write scheduler, fresh Desktop protection, automatic snapshot and Undo pipeline. It parks the row outside its parent, relinks its predecessor to the original successor, then deletes the row in one native transaction. It does not parse or rewrite rules and never writes tracks, ordinary playlists or playlist memberships. The result is `{"uuid":"…","parent_id":0}` (zero for the collection root), captured before deletion. Consumers refresh the tree after success; Undo restores the definition, opaque rules and exact sibling position. A missing UUID returns `smartlist_not_found`; invalid native links require the existing repair workflow.

## Play history

Engine DJ records played sets in `Database2/hm.db`, beside the library's `m.db`. Engine CLI reads that database read-only and never creates, changes, or repairs it. Its `Track` table holds copies of played tracks; each play resolves to a library track by exact stored path first and then by origin database UUID and origin track ID, as Engine's own Import as Playlist does. Plays that resolve to no library track remain listed as `missing`.

`GET /v1/sessions` and `session.list` return `{"available":true,"sessions":[...]}`, newest first by start time and then ID, like Engine's history list. Sessions Engine marks deleted, and sessions without a start time, are omitted. Without a history database the result is `{"available":false,"sessions":[]}`. Each session has:

| Field | Meaning |
| --- | --- |
| `id` | Session ID for inspection and import |
| `title` | Saved title, or Engine's label for an untitled session: `dd/MM/yyyy HH:mm (City)` in the recorded zone, where City is the zone ID's last segment; an empty or unknown zone uses the server's local time without a city. Engine files sessions whose start time is zero under "Older" with their raw title, so an untitled one has an empty title |
| `is_titled` | Whether `title` was saved rather than generated |
| `start_time` | Unix seconds, or `null` when the recorded start is zero |
| `timezone` | IANA zone ID Engine recorded, or empty |
| `drive` | Name of the drive the session was played from, or empty for this computer |
| `track_count` | Number of recorded plays, including repeats |
| `last_play_time` | Final recorded track start in Unix seconds, or `null` when no play was recorded at or after the session start |

Engine history only records the start of each play. `GET /v1/sessions?q=…` narrows the list to saved set titles or to tracks whose recorded title and artist match all search words, using case-insensitive search. A text-only search returns ordinary session summaries without resolving library tracks or requesting individual session details. Use `GET /v1/sessions?track=…` with a positive library track ID to find sets containing that track. This matches library identity using the same resolution as session inspection. The response echoes the requested ID in `track_id` and orders sets by the latest recorded play of that track. Sets without a timed play follow in their normal order. Combine `track` with `q` to narrow both ways. A malformed track ID returns `400 invalid_track`.

`GET /v1/sessions/{id}` and `session.inspect` add `entries` in Engine's play order (start time, then ID). Each entry has a one-based `position`, the played copy's `title`, `artist`, and `length`, `played_at` in Unix seconds, `status` (`available` or `missing`), and `track_id` for available plays. `played_at` is `null` for sessions without a timezone, which Engine shows without times. Both routes are also available under `/v1/libraries/{key}`, share the collection read barrier, and remain available while Desktop is running. Missing history returns `404 play_history_unavailable`, a missing or deleted session `404 session_not_found`, a malformed ID `400 invalid_session`, and an unreadable history database `503 play_history_unreadable`.

Play counts count history entries, because Engine keeps no play-count column; its history views count entries the same way. `lastPlayed` ignores plays without a reliable time. Plays are optional on track records: when the history database exists but cannot be read, track records report `null` like a library without history, and the session routes report `play_history_unreadable`. The session routes report a missing library as `404 library_not_found`.

### Reviewed playlist from a played session

`session.import` creates a new playlist holding a session's tracks in play order. It never changes the history, track metadata, or an existing playlist.

1. Submit `session` and `dry_run:true`. The preview is a collection read, remains available while Desktop is running, and creates no snapshot or undo record. Without `name`, the playlist takes the session's `title`; when a sibling already uses it, the name is numbered one past the highest numbered sibling (`Title 2`, `Title 3`, …), as Engine names imported history. An untitled session without a start time has no title, so it requires `name`. An explicit `name` is used exactly; a sibling with that name blocks creation. `parent` accepts a numeric playlist ID or an opaque playlist reference; omitted uses the collection root.
2. Review `entries`, in play order (start time, then ID), the order Engine's history track list numbers them. Engine's own import reads entries without an explicit order. Playlists hold each track once, so a repeated play keeps the track's first position and is marked `duplicate`. Plays of tracks no longer in the library are `missing` and block application unless reviewed with `skip_missing:true`; a session with no library track always blocks. Engine instead keeps such plays as references to their origin database; Engine CLI creates memberships only for tracks in the library. The preview returns `session`, `session_title`, `name`, `parent_id` (zero for root), `skip_missing`, `entries`, ordered `track_ids`, `duplicate_count`, `missing_count`, `can_apply`, and `plan_token`.
3. Apply the same options with `dry_run:false` and the returned `plan_token`, only when `can_apply:true`. The token binds the session's plays, options, destination, and library identity. Validation runs before Desktop checks, snapshots, and history, then repeats inside the apply transaction. Fresh Desktop protection, one safety snapshot, and one undo record cover the new playlist and its memberships; undo removes the playlist.

With `plays`, send the exact ordered selection as an array of `session:position` strings, for example
`["12:1","14:3","14:6"]`. `session` still supplies the default name. All listed sessions are reviewed in one
history read. Every reviewed entry identifies its `session_id`; the preview echoes the supplied selection and
marks available plays outside it as `excluded`. Unselected missing plays may be shown in the results but do
not block the write. A write requires at least one selected play and cannot apply if any selected play is
missing or if two selected plays resolve to the same track. Choose the later play's position if it belongs
later in the playlist. The plan token binds every pair and their order, even when changing a position would
produce the same track IDs. Omit `plays` to use the whole-session behavior.

The CLI shares these reads and the reviewed import:

```sh
engine-cli session list
engine-cli session inspect 12
engine-cli session import 12 --dry-run
engine-cli session import 12 --plan-token <reviewed-token>
```

Use a separate `--play SESSION:POSITION` flag for each selected play, in playlist order. Keep `--name`, `--parent`, `--play`, and `--skip-missing` identical between review and apply. Human output prints tables and counts; `--json` emits the structured HTTP results.


`smartlist.move` moves a saved definition identified by required `uuid`. Optional `to` is an ordinary playlist ID; omitted, empty or `0` means the library root. Optional `before` is a sibling ordinary playlist ID or `smart:<UUID>`; omitted or empty appends after every sibling. Smartlists cannot be parents. The native transaction parks the source outside its parent, joins its predecessor to its old successor, inserts it at the destination slot and restores its parent. Rules and edit time remain byte-identical, and no ordinary playlist, track or membership row is written. The original and final native graphs must validate. The operation uses fresh Desktop protection, snapshot and exact Undo, and returns held `{uuid,parent_id}` values without a post-commit read.

Invalid destinations return `smartlist_move_parent`; missing or wrong-parent anchors return `smartlist_move_anchor`; self anchors return `smartlist_move_self`; unchanged positions return `smartlist_move_unchanged`. Same-parent Smartlist name collisions return `smartlist_name_conflict`. A missing source returns `smartlist_not_found`, and invalid links require the existing repair workflow. Rejected moves and failed transactions preserve native rows.
