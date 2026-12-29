# engine-cli

Go CLI utility for managing, verifying, backing up, synchronizing, and repairing Engine DJ collection databases (`m.db`), playlist hierarchies, and album artwork caches.

## Product direction

Enable a better user experience than Engine DJ Desktop, not a parity port. Treat Desktop's workflows, limits, and interface as evidence, never as requirements; when they fall short, design the better experience.

The test for everything this CLI writes: close the app, open the library in Engine DJ Desktop, and it must work. Verify written data against the recovered schema and Desktop-written fixtures. Data that fails this test is a bug: fix the cause and repair affected libraries, rather than flagging it or working around it.

## Reference routing

Load the owning guide before modifying or designing the affected subsystem:

- **HTTP API, job scheduling, progress, and failure codes** (`internal/api/`, `internal/progress/`, HTTP handlers or operation envelopes): read [internal/api/AGENTS.md](internal/api/AGENTS.md) and [HTTP API and progress](docs/http-api.md).
- **Engine DJ to Rekordbox export** (`internal/migrate/`, `migrate export`): read [internal/migrate/AGENTS.md](internal/migrate/AGENTS.md).
- **Engine Companion desktop app** (`desktop/`): read [desktop/AGENTS.md](desktop/AGENTS.md) (and [capture UI evidence](desktop/README.md#capture-ui-evidence) for GPUI fixture or window captures).
- **Interface glossary** (`glossary/` or any change to Engine Companion interface parts): read [glossary/AGENTS.md](glossary/AGENTS.md).
- **CLI and HTTP operation contracts** (library discovery/lifecycle/preferences/backup/restore/verify/prune/register, playlists, Smartlists, tracks, batch transforms/capitalization/updates, LLM suggestions, play history, Rekordbox XML import, duplicates, undo CLI/HTTP): read [CLI and HTTP operation contracts](docs/internal/operations-contracts.md).
- **Database schema, snapshots, undo history, companions, identity, and sync** (`internal/db/`, `internal/history/`, `internal/backup/`, `internal/transfer/`, `internal/tags/`, `internal/colors/`, `internal/identity/`, `internal/fingerprint/`): read [Storage, history, and sync contracts](docs/internal/storage-and-recovery-contracts.md) and [fingerprints and references](docs/fingerprints.md).
- **Audio, artwork, embedded tags, upgrades, analysis, beat grids, waveforms, and managed tools** (`internal/acquire/`, `internal/track/`, `internal/analysis/`, `internal/beatgrid/`, `internal/waveform/`, `internal/performance/`, `internal/artwork/`): read [Media, analysis, and managed tools contracts](docs/internal/media-and-tools-contracts.md).
- **Library opening and creation**: read [Open libraries at explicit paths](docs/library-opening.md).
- **Architecture diagrams** (`docs/internal/architecture/`): read [diagram index](docs/internal/architecture/index.md).
- **Maintainer macOS Desktop repair handoff**: read [native repair handoff procedure](docs/internal/references/desktop-repair-handoff.md).
- **Maintained CLI skill** (any change to public commands, aliases, args, flags, defaults, env vars, output, or recovery): read and update [Engine CLI skill](skills/engine-cli/SKILL.md) and its linked command references.
- **Blood port and Blood version upgrades**: read [Blood guide](blood/AGENTS.md).

## Commands

- **Setup:** `just setup` (`go mod download`)
- **Build local binary:** `just build` (compiles to `bin/engine-cli`)
- **Run CLI:** `just run [args...]` (human mode) or `just run-ai [args...]` (`AGENT=1`)
- **Format / check formatting:** `just fmt` (`go fmt ./...`); `just fmt-check` fails on any tracked or new Go file `gofmt` would change.
- **Static analysis:** `just vet` or `just lint` (`go mod tidy -diff` and `go vet ./...`)
- **Run host tests:** `just test [new-output-directory]` runs uncached host tests with `pcm_native` and `-coverpkg=./...`, reports every package, and requires >= 90% aggregate statement coverage (40m timeout per package). Collections default to unique ignored `.tmp/coverage-*` directories. On Linux the suite stores temp files in `/dev/shm` when >= 16 GiB is free because fixtures sync databases constantly; set `TMPDIR` to use ordinary storage. Tests whose behavior depends on storage location call `testtemp.UseDisk`. Host results alone do not certify native package coverage.
- **Full local check:** `just check [collection-directory...]` runs `fmt-check`, `glossary-check`, `lint`, and `test`. Supplying collection directories also invokes the strict native coverage gate.
- **Certify native coverage:** `just coverage-check <linux-dir> <macos-dir> <windows-dir>` requires successful matching-source collections from all three native platforms and enforces >= 90% statement coverage for every package and the aggregate using exact integer comparisons. CI and release share this mandatory gate. Collect on each platform with `go run ./scripts/coverage collect --output <new-directory>` (complete suite on Linux/macOS; native Windows qualification suites on Windows because older command fixtures need POSIX shells, including native PCM and all platform-buildable source). Missing producers, changed source, incomplete inventories, altered profiles, and incompatible block layouts fail. No first-party package or source file is excluded; type/constant-only files have no instrumentable statements. Preserve complete collection directories when transferring artifacts.
- **Interface glossary:** `just glossary CODE...` re-photographs changed Engine Companion parts; `just glossary-check` (part of `just check`) flags entries whose code changed since their picture.
- **Architecture diagrams:** `just architecture` regenerates diagrams with `ARCHIFY_CLI` set to Archify 3.3.1's `bin/archify.mjs`. `just architecture-serve` serves the index via devhost (`--local` forces local routing); `just architecture-stop` stops serving.
- **Maintainer Desktop fixtures:** `just desktop-repair-handoff` requires a clean committed native macOS checkout and explicit reviewed source/golden revisions. It is not a public CLI command or Desktop acceptance result.

## Verification and delivery

- Run implementation verification locally with `just check`; preserve its required checks and coverage gates. Do not add CI workflows, provision runners, or require remote CI results for delivery.
- Do not create or use pull requests to deliver work. Review changes and integrate verified commits directly through the authorized Git workflow; record commit references and local verification evidence in the tracker.

## Setup and environment

- **Prerequisites:** Go 1.27.2+, `ffmpeg`, `ffprobe`, `just`, and Node 22+ (for `glossary-check`). Analysis tests use fake `ffmpeg`/`ffprobe` scripts on `PATH` that stream PCM sidecar files. `fetch-track`, `fetch-mix`, `tag-track`, and `agent-ask` are managed through `godeps/v2` (see [Media, analysis, and managed tools contracts](docs/internal/media-and-tools-contracts.md)).
- **Default library directory:** `$HOME/Music/Engine Library` (override with `-l <dir>` / `--lib-dir`).
- **API startup libraries:** `ENGINE_LIBRARY_PATHS` supplies semicolon-separated existing library directories to `api serve` (ignore empty entries, trim whitespace). Explicit `--library` flags replace the environment list; `--lib-dir` selects the unscoped default library.
- **Portable library storage:** Default backups live in `<lib-dir>/.engine-cli/backups/` and undo history in `<lib-dir>/.engine-cli/history/`. Library-contained history paths must follow the library when it moves.
- **Temporary files:** Production code uses the OS temporary directory for disposable workspaces, never project `.tmp/`, and removes its workspace on completion without removing the shared OS parent directory. Agent development artifacts may use project `.tmp/`. Atomic publication staging stays beside its destination to support same-filesystem rename.

## Repository-wide conventions

- **Maintained CLI skill:** Keep `skills/engine-cli/SKILL.md` and its linked command references synchronized in the same change as public commands, aliases, arguments, flags, defaults, environment variables, output, and recovery behavior. Use cobra-help-tree's native `SkillSource` and `SkillOmissions` integration; the executable prints installation instructions rather than embedding or loading repository Markdown. Run the maintained-skill drift test when changing the command tree.
- **Architecture documentation:** Keep diagram JSON specs and generated HTML together in `docs/internal/architecture/`, linked from its `index.md`. Review CLI/API, scheduling, mutation-safeguard, and persistence changes against the diagrams. Pin source evidence to inspected committed revisions, regenerate affected diagrams with Archify's full validation and browser gates, keep the regeneration recipe current, and serve delivery artifacts through devhost verifying their exact URLs before reporting completion. `.archify/` and browser receipts are local scratch. Never record private deployment hostnames in tracked files.
- **UI-driven contracts:** UI workflows drive HTTP API design and associated CLI output. Extend or reshape shared results when the UI needs richer data rather than constraining the UI to an existing shape. Keep CLI and HTTP results aligned, preserve stable entity identity, and retain snapshot/undo guarantees for mutations.
- **Desktop mutation guard and runtime checks:** Check whether Engine DJ Desktop is running, not whether it supports the host platform. Linux always reports `status: "ok"`, `running: false`, and empty PIDs without scanning processes. macOS and Windows inspect native process snapshots and distinguish a negative result from a failed check. Recheck immediately before every CLI/API library mutation, before snapshots or history writes; refuse mutations while Desktop is running or status is unknown. Read-only operations and dry runs remain available. A UI status observation is never authorization to skip the fresh check.
- **Snapshots, undo, and mutation results:** Every operation that modifies the source library (database, audio, artwork, duplicates) must create an automatic pre-mutation snapshot under `<lib-dir>/.engine-cli/backups/` (unless `--no-backup` is passed; read-only previews never snapshot) and support undo in both CLI and HTTP API. Mutations report what they changed (affected IDs, stored paths, operation flags) from values they already hold—never entity objects and never post-commit entity re-reads, so a failed follow-up read cannot report a committed change as failed.
- **Distribution and CLI output:** `engine-cli` targets non-technical DJs and music collectors; pre-compiled binaries are primary, and docs/output/errors must be clear without developer knowledge. Use plain text with no emojis, no static decorative headers (`=== ... ===`), and no raw stack traces, Go panic dumps, or internal runtime frames. Render trees with standard ASCII characters (`├── `, `└── `, `│   `), one line per node: `<title> [id:<id> tracks:<trackCount>]` (Smartlists: `<title> [smartlist:<uuid>]`). When `AGENT=1`, `true`, or `yes`, output compact, token-conservative key-value pairs or indented bulleted lists without Unicode tree symbols or banners.
- **Supported browser:** Chrome is the only supported browser for the hosted web app and Engine Companion. Name Chrome alone when recommending a browser; do not block or test other browsers unless asked.
- **Hermetic tests, physical paths, and Desktop check isolation:**
  - `just test` must remain 100% offline, hermetic, and deterministic using synthetic SQLite databases in `t.TempDir()`.
  - Because Engine CLI reports physical paths while macOS temp directories sit behind `/var`, packages comparing reported paths against `t.TempDir()` call `testtemp.UsePhysical()` (`internal/testtemp`) from `TestMain` (as `cmd/engine-cli`, `internal/api`, `internal/libraryops`, and `internal/playlist` do).
  - No test may reach the real Desktop process check. Only composition roots (`cmd/engine-cli`, `internal/api`, `internal/fixturecapture/handoffcmd`) call `systemcheck.Run`, through a `querySystem` variable swapped in `TestMain` with `internal/testdesktop`. Library packages accept the caller's check (`transfer.Options.CheckMutation`, Smartlist repair `checkMutation`) and refuse without one. Tests executing a built CLI compile with `-tags=testdesktop`. `internal/systemcheck`'s injection test enforces this.

## Git workflow

- Start every unit of work from the latest revision: `git fetch`, then fast-forward local `main` in the main checkout (`git merge --ff-only origin/main`). If it cannot fast-forward, `main` holds commits from a failed push; run `git pull --rebase` and `git push` before anything else. Never begin work on a stale `main`.
- Make every change in a linked worktree under `.workspaces/<name>` on a new branch from that up-to-date `main` (`git worktree add -b <branch> .workspaces/<name> main`). Never edit the main checkout directly; other sessions share it.
- Validate and commit in the worktree, then fast-forward the target branch from the main checkout (`git merge --ff-only <branch>`), rebasing the work branch first if the target moved. Remove the merged worktree and branch afterward. Commits and merges remain local; publish only through an explicit push or workspace synchronization.
- Never install automatic post-commit or post-merge push hooks. Global dotfiles Git hooks handle secret scanning independently of repository hooks.
- Never amend, rebase, or force-push commits already published upstream; fix mistakes with a follow-up change. Inspect staged changes for private hostnames before committing. A commit or merge does not authorize an automatic push.

## Boundaries

- **Always:** Record new standing instructions in the narrowest applicable `AGENTS.md` file immediately upon receipt (check with the user if existing instructions conflict).
- **Always:** Back up Engine DJ SQLite databases (`Database2/` and root `.db` files) before applying modifications.
- **Always:** For executable behavior changes, add or update meaningful behavioral tests, apply the `programming` skill's coverage scope and metrics, and maintain >= 90% statement coverage across all Go packages.
- Select affected tests and vet checks; run `just test` and `just vet` when their full scope applies or a protected gate requires them.
- **Never:** Perform lossy-to-lossy audio re-encoding when updating artwork or metadata (`-c:a copy` via `ffmpeg`).
- **Never:** Commit compiled Go binaries (e.g. `bin/engine-cli`) or master databases to git.
