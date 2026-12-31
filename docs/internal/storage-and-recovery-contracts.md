---
created_on: 2026-12-26 05:23
last_modified: 2026-12-26 05:23
status: current
---

# Storage, history, and sync contracts

Reference for contributors changing Engine DJ database handling, backup snapshots, undo history, companion databases, entity identity, acoustic duplicates, or library synchronization.

## Database schema and snapshots

- **Canonical library schema:** `library create` initializes native schema 3.0.2 from `internal/db/library_schema.sql` and never overwrites an existing `Database2` directory. Test-only synthetic schemas are never suitable for user libraries.
- **SQLite WAL backups:** Capture committed database content—including WAL pages—using the SQLite online backup API. Publish a snapshot directory only after all copies succeed; never copy live `.db` files directly or checkpoint the source database to make a backup.
- **Automated pre-mutation snapshots:** All database modification operations (`library sync`, `library refresh`, `library restore`, `library prune`, `library undo`, `playlist create`, `playlist import`, `playlist reorder`, `session import`, `playlist rm`, `playlist move`, `playlist track add`, `playlist track rm`, `playlist track move`, `track add`, `track upgrade`, `track rm`, `track move`, `track relocate`, `track artwork normalize`, `track duplicate merge`, `track analyze`, `track grid update`) must automatically create a snapshot backup in `<lib-dir>/.engine-cli/backups/` before applying changes, unless the user opts out with `--no-backup`. Read-only previews do not create safety snapshots.
- **Restore validation:** Enumerate all snapshot folders before touching live files; reject unreadable folders and snapshots containing no databases with `backup_unavailable`. Keep job observation and system checks responsive during restore.
- **Temporary files and atomic publication:** Production code uses the OS temporary directory for disposable workspaces, never project `.tmp/`, and removes those workspaces on completion without removing the shared OS temporary parent directory. Atomic publication staging stays beside its destination to support same-filesystem rename.

## Undo history and recovery

- **Reversible library operations:** Every operation that modifies the source library must support undo—including database changes, audio files, artwork, and duplicate-track operations—through both CLI and HTTP API.
- **Portable storage:** Undo history lives in `<lib-dir>/.engine-cli/history/` and must follow the library when it moves.
- **History scope:** `history.Run` takes a scope. `ScopeCollection` snapshots every Engine database before and after the operation; `ScopeFiles` operations (API `staging` and `filesystem` effects) never write Engine databases and copy none. Undo inherits the scope of the entry it reverses.
- **Affected files only:** Plan and preserve only files an operation will modify or delete. Database-only operations must not copy audio or artwork. Record file moves as reversible path changes rather than audio backups. Explicit library backups may include all databases and artwork.
- **Failed or cancelled operations:** Operations with unchanged captured state and no recorded moves, relocation, or pending recovery leave no history entry or new latest Undo target. Acquisitions declare each staged item's directory with `history.Workspace`; a failed operation whose only changes are inside declared workspaces also leaves no history entry. Retain undo records for database or other file changes, recorded file moves or library relocations, and pending recovery.
- **Unreferenced history storage:** Under the history lock, each operation removes saved objects, entry work directories, and temporary entries that no remaining entry references before it runs. Leave referenced storage and unrecognized names in place.
- **Undo conflicts and pending recovery:** Reverse an operation even after later library changes when there are no conflicts. Refuse conflicting undo by default; provide an explicit `--force` override. While an entry is pending (interrupted), every other undo—including dry runs and `--force`—fails with `history_recovery_required`; recover via the newest pending entry's `--dry-run` and `--force` with its plan token.
- **Dangling references:** Libraries can hold rows whose foreign key names nothing, such as performance data of a track removed by another program or an older release. Undo refuses only a restored image with a reference that dangles in neither the current database nor the state before the undone operation.

## Entity identity, registration, and duplicates

- **Entity identity:** Track changed tracks, playlists, and other entities using stable UUIDs or hashes so history and undo retain identity across moves, relocations, and playlist membership changes; names, paths, and membership alone are not identities.
- **Entity selection:** Prefer opaque `eng:<instance>:<kind>:<entity>` references from registered libraries. Numeric IDs remain library-scoped; exact track paths remain explicit selectors. Names, titles, and file basenames are display/search fields only. Track entity identity derives from Engine's origin pair; playlist lineage is persisted in `.engine-cli/identity.json`. Acoustic matches are evidence, not an immutable entity identity. See [fingerprints and references](../fingerprints.md).
- **Copied library registration:** Require explicit registration (`library register --new-copy`) to assign a copied library its own instance identity. Preserve identity when a library is relocated; do not derive instance identity from mount paths or silently treat cloned sidecar IDs as distinct sync peers.
- **Audio-based duplicate recognition:** Account for independently imported copies of the same audio using acoustic fingerprint evidence (Go Chromaprint over full audio decoded with FFmpeg, SHA-256 keyed in `.engine-cli/fingerprints/index.json`). Engine row IDs and origin identities alone do not establish musical uniqueness; duplicate detection must go beyond titles, filenames, and import lineage.

## Custom tags companion

- Library-local categories, named values, and multi-value track assignments belong to the enrolled `.engine-cli/tags.db` companion.
- Use native Engine origin pairs, revision-bound writes, and exact reviewed deletion/reconciliation impacts. Reads never enroll or repair storage.
- Snapshot, restore, undo, move, delete, and sync include explicit companion presence; independent database publications retain pending history on partial failure.
- Preserve assignments during unrelated edits, prune only origins removed by the current collection mutation, and union duplicate assignments onto the survivor. External removals require explicit reviewed `tag.reconcile` consent.

## Library sync

- Sync direction is explicit source to destination; USB selection resolves to the same path-based operation.
- Scope is selected playlist IDs (including descendants) or the library root.
- Dry runs are read-only previews shared by CLI and HTTP.
- Preserve destination-only content by default, require explicit `--mirror` for removals, and refuse unresolved conflicts.
- Sync baselines and mappings live in portable `.engine-cli/sync/` storage and must participate in undo.
