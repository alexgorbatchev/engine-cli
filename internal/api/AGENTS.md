# HTTP API (`internal/api`)

Read [HTTP API and progress](../../docs/http-api.md) and [Open libraries at explicit paths](../../docs/library-opening.md) alongside these rules when changing endpoints, job execution, progress events, or error codes.

## Transport and origins

- Expose all library, playlist, and track operations over loopback HTTP.
- Keep browser origins exact and opt-in (`--allow-origin`). Library-preference updates use `PATCH` with a successful cross-origin preflight.
- `ENGINE_LIBRARY_PATHS` supplies semicolon-separated existing library directories to `api serve` (ignore empty entries, trim surrounding whitespace). Explicit `--library` flags replace the environment list; `--lib-dir` selects the unscoped default library.

## Operation scheduling and barriers

- Share write serialization and collection access across all opened libraries.
- Read jobs may overlap each other and non-collection writes, including staging fetches and tool installs.
- Collection writes, restores, syncs, and unresolved filesystem writes exclude read jobs; pending collection writers must not starve behind new reads.
- Serialize all writes, including `library.backup`, `migrate.export`, non-preview `playlist.export`, and requests with `auto_install:true`. Backup and export retain their catalog `read` effect because they leave the source collection unchanged.
- Every dry run binds as a read in the shared `bind`, never per operation. Job retention evicts finished dry runs before any other finished job.
- Classify bound parameter effects before execution; keep cancellation and shutdown responsive while waiting.
- Set a five-second busy timeout on every pooled Engine SQLite connection.
- Direct collection and library-listing HTTP reads, opening libraries, and preference responses share the job collection barrier. Audio endpoints hold the barrier only through opening the file and release it before streaming. Keep job observation and system checks responsive during restore.

## Progress schema and failure codes

- Keep CLI and HTTP progress field names and types aligned with Fetch Track, including `job_id`, `sequence`, and string-valued `error`. Incorporate Fetch Track progress into overall Engine progress; every progress event carries a monotonic completion percentage from `0` to `100`, with `100` reserved for successful completion.
- Preserve upstream event details under `source`; retain structured `{code, message}` errors for HTTP job/status and request responses.
- Phases are stable IDs listed in [docs/http-api.md](../../docs/http-api.md), never interpolated text (put tool, dependency, or file names in `subphase` or `message`).
- Every loop over a batch's items reports `processed` and `total` through `progress.Item`, counting failed items as processed.
- Every reported failure carries a stable code: `code` in structured HTTP errors and `error_code` alongside string-valued progress, acquisition, staging, migration, and history errors. Classify typed causes rather than parsing messages. Use `operation_failed` for unclassified failures and document new codes in [docs/http-api.md](../../docs/http-api.md).
- Diagnostic messages are not UI copy; browser consumers map codes to user-friendly guidance and never render raw server errors.

## Request and response contracts

- **UI-driven contracts:** Extend or reshape shared CLI/HTTP results when the UI needs richer data rather than constraining the UI to an existing response shape. Keep CLI and HTTP results aligned, preserve stable entity identity, and retain snapshot/undo guarantees for mutations.
- **Batch UI reads:** When a UI needs details for multiple entities, accept multiple explicit identifiers in one CLI/API request and return identifiable results together rather than requiring one request per item. Define ordering, limits, and per-item failure behavior; ask for clarification when the UI workflow or required response is unclear.
- **Mutation results:** Report what changed (affected IDs, stored paths, operation flags) from values already held—never entity objects and never post-commit entity re-reads.
- **Library listings identity:** Opened-library and known-library listings expose the opaque path `key`, Engine `engine_uuid`, and the sync `instance` identity with its `registration` state, read fresh on each request. Clients build links on `instance`, never on paths or keys.

## Testing requirements

- `internal/api` is a composition root for Desktop checks: call `systemcheck.Run` only through `querySystem`, swapped in `TestMain` with `internal/testdesktop`.
- Call `testtemp.UsePhysical()` in `TestMain` so path assertions match physical paths on macOS.
