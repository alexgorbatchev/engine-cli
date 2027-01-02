# Engine CLI in Blood

This review build targets Engine CLI at `64fcdb125d93f95bca9c5bd521606fa0308a5e08`, the revision Engine UI uses, and was compared with it on synthetic libraries. The build runs native Blood code with SQLite and the pinned Engine Library, DJTools and CLI Command Kit packages. Support is limited to the commands in this document. Use a copy of an Engine library when evaluating the review build.

## Build

Use Blood 0.0.28 and SQLite 3.55.0. Put the compatible `sqlite3` executable first on `PATH` for the native tests. Set `ENGINE_CLI_SQLITE` to an absolute path to select the executable used by the CLI. The macOS system `sqlite3` 3.51.0 lacks an option required by the pinned Engine Library.

```sh
cd blood
just setup
just check
just test
just build
./engine-cli --help
```

## Commands

| Command | Behavior |
| --- | --- |
| `tool inspect TOOL` | Reports the detected version, required version and native JSON availability for a managed tool. |
| `tool dependencies inspect TOOL` | Reports the tool's dependency checks in its own managed executable context. |
| `tools inspect` | Reports all four tools and their shared requirements, retaining each tool's observed copy and version. |
| `library refresh` | Copies the tags and size of every audio file over its track and lists audio below the library folder that no track names. The API also reviews the changes first and applies chosen ones. |
| `library tag-copies repair` | Folds `-upgraded-` tag-edit copies back into their original files. Review with `--dry-run`, then apply with `--plan-token`. |
| `library delete PATH` | Deletes a library's databases and artwork, and with `--delete-media` the audio it uses. `--keep-shared` keeps files that another known library uses. Review with `--dry-run`, then apply with `--plan-token` and `--confirm-path`. |
| `library move PATH --destination FOLDER` | Moves a whole library, its history included. Undo moves it back. Review first, then apply with `--plan-token`. |
| `library media aggregate PATH` | Copies or moves audio from outside the library folder into it and updates the track paths. `--mode` and `--shared-mode` take `copy` or `move`. Review first, then apply with `--plan-token`. |
| `playlist list` | Lists the saved hierarchy in sibling order. Agent mode gives an indented plain-text list. |
| `playlist inspect ID...` | Reads up to 500 positive numeric IDs in request order. JSON preserves unresolved membership entries and saved member order. |
| `playlist create NAME [--parent ID\|REF] [--folder] [--tracks ID\|REF\|PATH]...` | Creates a playlist at the root or appends it under an existing parent. `--tracks` starts it with up to 500 tracks in the given order. The playlist and its tracks are saved together or not at all. Engine stores folders and playlists in the same native table. |
| `playlist move ID\|REF --to ID\|REF\|0 [--before ID\|REF]` | Moves a playlist or folder, including its descendants, and keeps memberships. Use zero for the root. Without an insertion sibling, the operation appends within the destination. Updates native Smartlist paths and links. |
| `playlist rm ID\|REF [--force] [--dry-run]` | Deletes the selected playlist or folder and its memberships. Use `--force` (or `-f`) when it contains child playlists or saved Smartlists. The preview reports how many playlists, Smartlists and memberships would be deleted. |
| `playlist reorder ID\|REF --rows ROWS --drop GAP` | Preview with `--dry-run` and repeat the same move with `--plan-token` to apply. Rows and gaps are zero-based. Repeat `--rows` and `--view` or pass comma-separated lists. A supplied `--view` lists local track IDs in saved order (or reverse order with `--descending`). Filtered views retain hidden and unresolved native memberships. The preview token is specific to this build and the selected library. |
| `playlist export ID\|REF --path PATH` | Reviews and creates an M3U or M3U8 using saved direct membership order and native track origins. Use `--dry-run` first, then repeat the options with `--plan-token`. |
| `playlist export --folder PATH --identifiers ID,...` | Writes one file for each playlist into a folder. `--tracks ID,... --name NAME` writes one file with the given tracks instead. See [Playlist files](#playlist-files). |
| `playlist import PATH --name NAME` | Reviews local M3U/M3U8 entries against existing tracks. Repeat the options with `--plan-token` to create the playlist. `--unique-name` adds a number when the name is taken. Unresolved entries require a review with `--skip-missing`. Apply returns an undo ID. |
| `playlist track add ID\|REF TRACK...` | Append tracks in request order. Existing members stay where they are. |
| `playlist track rm ID\|REF TRACK...` | Remove direct memberships and retain the tracks in the collection. |
| `playlist track move SOURCE DESTINATION TRACK...` | Remove from the source and append to the destination. If the destination already contains a track, keep its existing position. |
| `playlist rename ID NAME` | Renames a playlist or folder, keeps its links and moves the Smartlists saved below it. |
| `session list` | Lists played sessions newest first. With `--json`, `available:false` indicates missing history or missing native history tables. |
| `session inspect ID` | Reads every play in order, including repeats and plays with no corresponding collection track. Use `--json` for raw Unix timestamps and track IDs. |
| `session import ID [--play SESSION:POSITION]...` | Reviews a new playlist from played tracks: the whole session, or the chosen plays in the order given, also from other sessions. Repeat the preview options with `--plan-token` to apply. |
| `staging list` | Lists staged tracks and mixes in creation order, oldest first. Supports `--json`. |
| `staging inspect ID` | Reads a staged track or mix, including the ordered children of a mix. Supports `--json`. |
| `staging rm ID...` | Removes the selected staged tracks and mixes. Removing a mix also removes its staged children. A queue-owned item blocks the whole request. Use `library history` to find its operation ID. |
| `staging retry ID` | Retries a failed staged track, or the failed tracks of a staged mix, through the installed companion. Supports `--json`. |
| `staging import ID...` | Installs ready staged audio under the library's `Music/staging` folder and adds it to the collection. Use `--to-playlist ID\|REF` to append the imported tracks to an existing playlist and `--json` for structured results. |
| `mix inspect QUERY` | Previews a mix and its tracklist through an installed Blood `fetch-mix` build. Accepts a search query or URL and supports `--json`. The preview neither downloads tracks nor stages them in the Engine library. |
| `mix candidates QUERY` | Returns a candidate list through an installed Blood `fetch-mix` build and saves a selection token. It records no undo entry. |
| `mix fetch QUERY` | Downloads a tracklist through Blood `fetch-mix`. Staging retains the ordered tracks, including failed downloads. A mix with usable audio returns an operation ID even if some tracks failed. |
| `track inspect ID...` | Reads up to 500 positive numeric IDs in request order. Inline art can be returned. Artwork-cache lookup and play history are unavailable. |
| `track duplicate list` | Lists possible duplicates by artist and title, filename and duration, or both. Select a rule with `--type metadata` or `--type filename-len`. Overlapping matches share one group. Use `--json` for structured results. |
| `track duplicate inspect ID\|REF...` | Compares track format, bitrate, duration, file size, saved cues, loops, play status and direct playlist memberships in request order. Stable references require a registered collection. |
| `track duplicate scan` | Fingerprints the audio of the collection, or of `--ids` or `--refs`, and groups tracks that look or sound like duplicates. Needs FFmpeg. |
| `track duplicate merge ID... --keep ID` | Merges duplicates into the kept track and keeps the audio files. `--performance-from ID` copies cues, loops and beat grid from one of them. |
| `track upgrade ID` | Downloads better audio for a track through Blood `fetch-track` and keeps its information and playlists. `--keep-timing` or `--clear-timing` decides what happens to cues and grids. |
| `track analyze ID\|REF\|PATH...` | Analyzes BPM, musical key, and beat grids with Blood using FFmpeg and FFprobe on PATH. Accepts `--bpm`, `--key`, `--grid`, `--bpm-range`, `--missing-only`, and `--json`. Analyzes up to four tracks concurrently and reports results in request order. Completed writes survive cancellation and share one operation ID. |
| `track tags inspect SELECTOR...` | Reads embedded media metadata through managed `tag-track`. Accepts local files, collection IDs and stable references, or `--staging-id`. Batch options retain order and report individual failures. |
| `track tags edit --edits JSON` | Writes per-file values into audio files after a review with `--dry-run`, and copies file values into track info. Apply with `--plan-token TOKEN`. See [Embedded track tags](#embedded-track-tags). |
| `track tags update SELECTOR...` | Writes the same `--title`, `--artist`, `--album`, `--genre`, `--date`, `--comment` or `--artwork` into every selected file. An empty value clears a field. `--dry-run` shows the result without writing. `--lookup replace` fills the other fields from an online match. |
| `track candidates QUERY` | Returns a candidate list through an installed Blood `fetch-track` build, the collection tracks that the search and each candidate name, and a selection token. It records no undo entry. |
| `track fetch QUERY` | Downloads a track into staging through an installed Blood `fetch-track` build. Returns the staged item and companion result. |
| `track verify SELECTOR` | Reports spectral bandwidth, peak, RMS, and suggested gain through an installed Blood `fetch-track` build. Accepts a path, URL, collection ID or stable reference, or `--staging-id`. Use `--min-bandwidth-khz` to set the cutoff. Without `--min-bandwidth-khz` the cutoff is 19 kHz. `--auto-install` allows the installed companion to provision its own dependencies. The HTTP operation `track.verify` also takes batches, and records each local verdict so track listings show it until the file's content changes. The command does not record verdicts. |
| `track update ID\|REF\|PATH` | Edits collection fields only. Accepts `--title`, `--artist`, `--album`, `--genre`, `--comment`, `--label`, `--composer`, `--remixer`, `--year`, `--rating` and `--key`. An explicit empty string clears a text field other than title. The rating is 0–5. Key accepts a note name or Camelot key. `--artwork FILE` sets the cover from a PNG, JPEG or GIF image and `--clear-artwork` removes it. |
| `track batch update ID\|REF\|PATH...` | Reviews the exact collection metadata changes and applies them together. Supports the fields and cover options from `track update`. |
| `track batch find-replace ID\|REF\|PATH...` | Reviews literal or regular-expression replacements in selected text fields. Add `--match-case` for case-sensitive matching. |
| `track batch capitalize ID\|REF\|PATH...` | Reviews `upper`, `lower`, `title`, `smart_title` or `fix_case` casing in selected text fields, with neutral or language-specific rules. |
| `track batch transform [ID\|REF\|PATH...] --steps JSON` | Reviews up to 16 ordered cleanup steps on named tracks, a `--playlist` or the whole `--library`. See [Batch track metadata](#batch-track-metadata). |
| `track rm ID\|REF\|PATH...` | Removes tracks from the collection and its playlists. `--delete-file` also deletes audio that nothing else uses. See [Track files](#track-files). |
| `track move ID\|REF\|PATH DESTINATION` | Moves or renames a track's audio file and stores its new path. |
| `track relocate --from PREFIX --to PREFIX`, `track relocate --search-root FOLDER` | Stores new paths for audio that was moved outside this CLI. |
| `track color list` | Lists color assignments in local track order and counts assignments whose origin is absent. |
| `track color inspect ID\|REF\|PATH` | Reads one track color and the shared track-color revision. |
| `track color update ID\|REF\|PATH --color '#RRGGBB' --revision HASH` | Sets a saved color. Use `--color=` to clear it. Get the revision from `track color inspect`. |
| `track color batch-update --tracks SELECTORS --color '#RRGGBB' --revision HASH` | Reviews one color for up to 500 tracks with `--dry-run`, then applies it with `--plan-token`. `--color=` clears the colors. |
| `track color reconcile --revision HASH` | Reviews colors for unavailable tracks with `--dry-run`. To remove the reviewed colors, repeat with `--plan-token` in place of `--dry-run`. Get the revision from `track color list`. |
| `tag category list` | Reads the custom-tag categories in their saved order, with each one's choice mode, its values, per-value counts and the current revision. |
| `tag category create NAME`, `tag value create NAME --category ID` | Adds a category, or a value to a category. |
| `tag category update ID --name NAME`, `tag value update ID --name NAME` | Renames a category or value. |
| `tag category move ID [--before ID]`, `tag value move ID [--before ID]` | Moves a category or value before a sibling, or to the end without `--before`. |
| `tag category mode ID --mode multiple\|single` | Lets a track hold several values of a category, or only one. `single` is refused while a track holds more than one. |
| `tag category delete ID`, `tag value delete ID` | Deletes a category or value with its assignments, after a review. |
| `tag value merge ID --into ID` | Moves a value's tracks and tag playlist queries to another value of the same category and deletes it, after a review. |
| `tag reconcile` | Removes the assignments of tracks the collection no longer has, after a review. |
| `tag playlist list` | Lists the playlists that follow tag, color and rating queries, with their queries and track counts. |
| `tag playlist create NAME --query JSON` | Creates a playlist in the `Tags` folder that holds every track the query selects. `--dry-run` shows the final name and the number of tracks. |
| `tag playlist reconcile [--id ID]` | Brings one tag playlist, or all of them, back in line with its query. |
| `tag playlist delete ID [--keep-playlist]` | Deletes a tag playlist. `--keep-playlist` leaves an ordinary playlist behind. |
| `track custom-tags list` | Reads the same categories and revision with saved assignments in local track order. |
| `track custom-tags inspect ID\|REF\|PATH` | Reads a track's assigned values and the current revision. |
| `track custom-tags batch-inspect --tracks SELECTORS` | Reads per-value counts across up to 500 track selectors. Repeat `--tracks` or separate selectors with commas. Quote CSV fields containing commas. |
| `track custom-tags update ID\|REF\|PATH --values VALUES` | Replaces all values on one track. Use `--values=` to clear them. |
| `track custom-tags batch-update --tracks SELECTORS --add VALUES --remove VALUES` | Adds and removes values on up to 500 tracks, after a review. Use an explicit empty list for the action you want to omit. |
| `track cue inspect ID\|REF\|PATH` | Reads native hot cues and loops through DJTools. The revision equals the Go build's. |
| `track cue set ID\|REF\|PATH --slot A --position SECONDS --color '#RRGGBB' --revision HASH` | Sets one hot cue at an exact source position. Add `--name TEXT` to set its name. Preview the same edit with `--dry-run`. |
| `track cue clear ID\|REF\|PATH --slot A --revision HASH` | Clears one slot. Preview the same edit with `--dry-run`. |
| `track grid update ID\|REF\|PATH` | Edits native saved beat timing and updates the track BPM. Use `--dry-run --json` to preview the edited grid. |
| `library sync --from PATH --to PATH` | Copies chosen playlists, or the whole library with `--root`, into another library. Review with `--dry-run`, then apply with `--plan-token`. `--mirror` also removes what the source no longer has. `library sync recent` lists earlier pairs. |
| `migrate export --source PATH --target FOLDER` | Copies audio and writes Rekordbox XML. Review with `--dry-run`, then apply with `--plan-token`. |
| `migrate import XML` | Imports a Rekordbox XML playlist tree. Options decide what happens to missing, existing and ambiguous audio. Review with `--dry-run`, then apply with `--plan-token`. |
| `library fixture capture --before FOLDER --after FOLDER --out-dir FOLDER` | Archives and describes what changed between two offline copies of a library. |
| `library verify` | Read-only check of the whole collection. Names tracks whose audio is missing, on a volume that is not mounted, unreadable or of another size, missing album art records, unresolved playlist members and empty playlists. `--json` adds counts of external audio, unused artwork, artwork that is not square, fingerprinted tracks, leftover performance and prepare list rows, and damaged Smartlists. If a table or a playlist cannot be read, the command fails without a report. |
| `library discover [PATH...]` | Finds libraries at the supplied roots and their `Engine Library` and `Music/Engine Library` paths. With no roots, checks Music and the attached local drives on macOS and Windows. Elsewhere, pass paths to check attached drives. Reads database headers and registration metadata. Remembers found paths in the local state database, selectable with `--state-db`. Supports `--json`. |
| `library preferences list` | Lists known paths, sidebar names, visibility, retirement, and registration status. Supports `--json` and `--state-db`. |
| `library preferences update <path>` | Changes the local sidebar name or visibility. Use `--name NAME`, `--hidden`, or `--hidden=false`. Supports `--json` and `--state-db`. |
| `library register [--new-copy]` | Register the collection for stable references. On a copied collection, use `--new-copy` to assign a distinct instance ID and retain playlist lineage. Changes are backed up by default and can be undone. |
| `library entity list` | List stable track and playlist references from a registered collection. Supports `--json` and does not change the collection. |
| `library backup [PATH]` | Saves the Engine databases, the artwork cache and the color, tag and import stores. Choose a parent directory with the optional path or `-o, --out-dir PATH`. Name the backup with `--label` and `--reason`. `--list` lists backups without writing. |
| `library restore BACKUP` | Puts a backup back into the library that `--lib-dir PATH` names. Review with `--dry-run`, then apply with `--plan-token TOKEN`. One undo reverses a restore. Supports `--json`. See [Library backup and restore](#library-backup-and-restore). |
| `library history` | Lists every recorded change, newest first, with the rows it changed. `--json` returns the full entries. See [History and undo](#history-and-undo). |
| `library undo [HISTORY-ID...]` | Undoes the latest change or the given ones. Several IDs undo together as one change. Review with `--dry-run`, then apply with `--plan-token`. Later edits of the same values stop the undo unless you add `--keep-later` or `--force`. |
| `api serve` | Starts the [HTTP API](#http-api) on 127.0.0.1. |
| `ai list`, `ai inspect PROVIDER` | Reads provider information from fetch-mix 2.1.4 or newer. Use `--json` for compact output. Requires no selected Engine library. |
| `system volumes` | Lists the mounted volumes with their format, size and free space. `--json` adds what each volume can hold. |
| `system check` | Desktop status requires no library. macOS and Windows read the process list from the kernel without a time limit, so a busy computer still gets an answer. The Windows path is untested. Linux reports Desktop absent. Unavailable status fails closed. |
| `help`, `--help`, `--version`, `completion`, `skill` | Native command-tree help and version. Help wraps to `COLUMNS` when it is set, otherwise to the terminal's width. Help that goes to a file or a pipe is not wrapped. Completion supports Bash, Zsh, Fish and PowerShell. The skill links to this reference for the Blood build. |

Except where shown above, native command spelling and help may differ. Use `--json` for structured results on the inspect, edit, verify, history, undo and system-check commands. The Go commands `library history` and `library undo` have no `--json` option. Structured reorder previews report `playlist_id`, `track_ids`, `can_apply` and `plan_token`. Applied membership edits return the affected playlist and track IDs plus an `undo_id`. An unchanged add or same-playlist move creates no receipt. Membership batches commit together and accept up to 500 local track IDs, exact stored paths or registered references. Create, move, removal, reorder and membership commands accept stable playlist references. Create and move return the playlist ID, title, parent ID and undo ID in JSON. An unchanged move returns an empty undo ID and creates no backup or receipt. Playlist reads and checked reorder resolve native origins first, then use the local track ID for memberships with the collection UUID. Individual add, remove and move still require a unique native origin for each selected track. `--lib-dir PATH` or `-l PATH` chooses the library and defaults to `~/Music/Engine Library`. `AGENT=1` selects compact agent output. Managed inspection commands emit progress events. Other commands use numeric selectors in the chosen library.

`library`, `playlist`, `track` and `migrate` commands report progress on stderr while they run. `--progress-json` writes each event as a JSON line instead, and a failure then arrives as a final `error` event with its `error_code` in place of the printed message.

Every custom-tag edit except those of `tag playlist` takes `--revision HASH`, the revision that any of the reads reports. An edit is refused with `tag_revision_stale` if the tags changed since. `tag playlist create` accepts a revision and checks it when given. Edits that need a review run with `--dry-run` first. Repeat them with `--plan-token TOKEN` in place of `--dry-run`; they are refused with `tag_plan_stale` if the review no longer matches. Each edit takes a backup by default and returns an undo ID.

Adding a value of a single-choice category to several tracks replaces the value they hold, and the review names it.

Tags live in `.engine-cli/tags.db`. This build reads versions 1, 2 and 3 of that store. A read never changes it or creates a missing one. The first edit of an older store upgrades it to version 3 in the same transaction: the categories and values keep the order they were listed in and stay multiple-choice. Undoing that edit restores the older version. A newer store is refused.

A tag playlist query is a JSON object with any of `tags_any`, `tags_all`, `tags_none`, `untagged`, `colors`, `rating_min`, `rating_max` and `missing`. Tags are value IDs. Colors are `#RRGGBB`, `none`, or `other` for a color outside Engine's palette. `missing` takes `rating`, `color` and `tags`. Tag, color and rating edits update these playlists in the same history entry. `playlist track` commands refuse to edit a tag playlist, and deleting one also forgets its query.

Track colors live in the library's companion SQLite database. Ordinary reads and edits retain assignments for unavailable origins. Apply and undo require Desktop to be closed. Changed edits return an undo ID and take a safety snapshot by default, including the existing color database when present. Use `library undo` with that ID to restore the previous assignments.

Over HTTP, `track.add` puts audio files into the collection one at a time, optionally moving them into the library's `Music` folder, adding them to a playlist and analyzing them. A file that cannot be added stops the batch and the files before it stay added. `track add` is the command for it and prints what it added, also when a later file fails.

Over HTTP, `tool.upgrade` installs a helper program's latest GitHub release into `$XDG_DATA_HOME/engine-cli/bin` after checking it against the release's `checksums.txt`; it needs `curl` on `PATH`. Releases are kept in a versioned folder that the Go build does not read. `tool.dependencies.install`/`update` ask one helper to change the programs it depends on, and `tools.dependencies.install`/`update` do so everywhere a named dependency is needed. `tool upgrade`, `tool dependencies install`/`update` and `tools dependencies install`/`update` are the commands.

## Staged track and mix downloads

Run `track fetch QUERY --json` to download into the library's staging area. For a reviewed choice, run `track candidates QUERY --json` first, then repeat the query and search options with `--selection-token TOKEN --candidate-url URL`. The URL must appear in the saved candidate set. Fetch uses local FFprobe and extracts any attached image with FFmpeg.

Successful downloads report an operation ID for `library undo ID`. Failed or cancelled downloads remain visible in `staging list` without a history entry. Use `staging inspect ID` to see the error. The command accepts staging downloads only and refuses `--import` before downloading.

Over HTTP, `track.candidates` also reports which collection tracks the search and each candidate name, and `track.fetch` with `import: true` downloads and imports as one change with one undo entry. An import is withheld when the collection already has the artist and title at about the same length; `if_owned: "import"` imports it anyway. `mix.candidates` searches for tracklist sources, and `mix.inspect` reads a tracklist without writing to the library; `with_plan: true` returns its tracks matched against the collection with a `plan_token`. Searches record no undo entry.

Run `mix fetch QUERY --json` to stage the mix and its tracks. `mix candidates` provides a selection token for the same `--selection-token` and `--candidate-url` workflow. A mix returns success when at least one track stages successfully. Check the mix and each track's status to see which downloads failed. The history entry covers the mix's working files and staged tracks. A mix with no usable tracks returns an error and retains staging for inspection.

Close Desktop, then run `staging import ID... --to-playlist ID --json` to add staged audio to the collection. Passing a mix imports each ready track once. Failed tracks stay staged and appear under `failed` with an error code. The command prints one operation ID covering the whole import. `library undo ID` removes the imported tracks and installed audio, restores the staged files, and keeps later unrelated edits. Undo refuses if the installed audio has changed. The Go and Blood CLIs can undo each other's completed imports.

An interrupted import blocks further edits until you recover it with `library undo ID --force`.

## Embedded track tags

Use `--path` to select a file whose name looks like a track ID. Repeat `--paths` or `--staging-ids`, or give them comma-separated values with CSV quoting for paths that contain commas. Library-backed selectors read the saved collection without writing to it. Staged media must be regular files within staging. A batch returns successful inspections and individual errors in request order, and exits with failure if any inspection failed. Use `--json` for compact output.

Reading and writing tags needs `tag-track` 1.6.0 or later, `ffmpeg` and `ffprobe`. `--auto-install` installs `tag-track` when it is missing or outdated, as `tool upgrade tag-track` does.

`track tags edit` takes a JSON list with up to 200 files:

```json
[{"identifier": "12", "title": "New title", "comment": ""}, {"identifier": "13", "take": ["artist", "date"]}]
```

A field you leave out stays. An empty string clears it. `take` copies the file's value into the track's own info, where a date becomes the year. An entry can name a file with `path` or `staging_id` instead of `identifier`, without `take`. A review is refused with `file_tags_plan_stale` once a file or one of the shown values has changed.

A write tags a copy, checks that its compressed audio equals the original's, and then replaces the original. The file keeps its name, permissions and owner. The track's row gets the new file size and the edited fields. If the row cannot be saved, the original file returns. A staged item keeps its original file and plays the tagged copy from then on. Files outside the collection and staging change in place without a collection backup.

One failed file leaves the others written. The command then prints every file's outcome and exits with failure.

Undo restores the whole file, including its cover, and gives every track that uses the file its size again, also through a link. The undo review lists the tags that change under `file_tags`. The undo stops with `undo_shared_audio` if the size changes and another known library uses the file, or if a known library cannot be read.

## Played sessions

Sessions read `Database2/hm.db` and inspect resolves saved track copies against `Database2/m.db` by exact path, then exact origin ID and database UUID. The history reader does not create or modify either database. SQLite may use sidecars to read committed WAL data. Displayed times and generated titles use the host's installed IANA time zone data. An empty or unknown zone uses local time. Inspect does not display a play time when the recorded zone is NULL.

Import keeps the first play of each resolved track in play order. Review with `--dry-run` and, if needed, `--skip-missing` to omit missing tracks. The destination defaults to the collection root and the playlist name defaults to the session title with a numeric suffix when the title is taken. Apply takes a safety snapshot by default and returns an undo ID. It writes only to the main collection database and uses the same destination and recovery safeguards as playlist file import.

## Playlist files

Import accepts UTF-8, Windows-1252 and ISO-8859-1, local paths and local file URIs. It keeps the order of first occurrence and uses the exact stored track identity. The destination needs an unambiguous chain of siblings and saved ancestors. Saved Smartlists stay as they are.

Apply compares the destination and the exact stored track rows with the review inside the transaction that saves the playlist. Other playlists may change between review and apply. Media presence and path aliases are checked immediately before the write, outside the transaction. `--unique-name` adds a number to a name that is taken, and the result tells the name that was used. Close Desktop before apply or undo.

An import that was interrupted leaves an entry without a result. Later writes stop until you recover it, as [History and undo](#history-and-undo) describes. Review tokens are specific to this implementation.

Export accepts a numeric playlist ID or a stable reference. Review reports unresolved and unavailable media. To omit those entries, include `--skip-unavailable` in both review and apply. Supply `--path-mode relative` for paths relative to the destination directory. M3U and M3U8 use UTF-8 by default. M3U also accepts `--encoding windows-1252` and `--encoding iso-8859-1`.

Apply checks the Blood preview token against the current source and destination. The destination directory must exist and the destination file must be new. A new file may be visible during the write. Export reads the collection and creates only the requested file.

With `--folder`, export writes files into an existing folder. They are M3U8 files unless `--encoding` names a Windows or ISO encoding. `--source PATH` reads the playlists from another Engine library, for example one on a USB drive.

- `--identifiers` takes several playlists and writes one file for each, named after the playlist. Characters that a drive cannot store are replaced, and a number is added to a name that is taken.
- `--tracks` with `--name` writes one file with the given tracks in the given order.
- Files on the same volume as the audio use relative paths. Other files use absolute paths.
- `--dry-run` lists the files, their names and the tracks that are left out. Existing files are never replaced.
- When an export stops or is cancelled, the files it finished stay, and the result lists them. The API takes their names in `resume_names` to write the remaining files under the names of the first attempt.

## HTTP API

`api serve` prints its address and runs until SIGINT or SIGTERM. Stopping it cancels queued jobs and reads, waits for started writes to finish and exits with status 0. Job status is kept in memory only.

| Option | Behavior |
| --- | --- |
| `--port PORT` | Listens on 127.0.0.1 at this port. The default is 8787, and 0 selects a free port. |
| `--allow-origin ORIGIN` | Permits a browser origin. Repeat it or separate origins with commas. |
| `--library PATH` | Opens another library at startup. Repeat it for several. `ENGINE_LIBRARY_PATHS` holds a semicolon-separated default. |
| `--state-db PATH` | Selects the database that keeps library preferences and write request IDs. |
| `--browse-music-folder PATH` | Lets `GET /v1/system/browse` list this music folder. Repeat it for several. `ENGINE_BROWSE_MUSIC_FOLDERS` holds a default in `PATH` list syntax. |
| `--approve-browse-volume PATH` | Lets the same route list a mounted removable drive, on macOS and Linux. Repeat it for several. `ENGINE_APPROVED_BROWSE_VOLUMES` holds a default in `PATH` list syntax. |

The global `--lib-dir` and `--no-backup` options apply to the server's default library and writes. Every request needs a loopback `Host`, and a browser request needs an allowed `Origin`. Request bodies are limited to 1 MiB, except that `track.batch.update` accepts up to 11 MiB and cover uploads up to 9 MiB because they carry an image.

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
| `GET /v1/system/browse?kind=import\|export&root=&path=&q=&after=` | Lists the approved locations, or 100 entries of one folder in them, for a browser on this machine. Hidden, system and linked entries are left out. |
| `GET /v1/tracks?ids=\|refs=`, `GET /v1/playlists?ids=\|refs=` | Reads up to 500 tracks or playlists in request order. |
| `GET /v1/tracks/{id}` | Reads one track by numeric ID or registered reference. |
| `PUT /v1/tracks/{id}`, `PUT /v1/requests/{request}/tracks/{id}` | Edits a track from a `multipart/form-data` body with one `artwork` image and an optional `metadata` JSON object of `track.update` fields. |
| `GET /v1/tracks/{id}/performance`, `GET /v1/tracks/{id}/beatgrid` | Reads saved cues and loops, or the saved beat grid and its lock. |
| `GET /v1/tracks/revision` | Changes with every commit to the collection. |
| `GET /v1/tracks/overviews?ids=` | Reads the overview waveforms that Engine stored for up to 500 tracks, in request order. A track without one has an `error_code`. Browsers may keep the answer and check it with its `ETag`. |
| `GET /v1/tracks/{id}/audio` | Sends the original audio file, with `HEAD`, one byte range and `Last-Modified` conditions. |
| `GET /v1/tracks/{id}/artwork?size=full` | Sends the saved artwork. Without `size=full` it prefers the small image in the database to the cached file. |
| `GET /v1/tracks/{id}/waveform` | Measures the low, mid and high levels of the audio, as single-precision values for 105 blocks a second. |
| `POST /v1/tracks/{id}/pcm`, `GET /v1/pcm/{id}`, `GET /v1/pcm/{id}/windows?start_frame=&frame_count=`, `DELETE /v1/pcm/{id}` | Prepares audio as stereo samples at 44100 or 48000 Hz (`format` is `f32le` or `s16le`), reads up to 96000 frames at once and releases it. |
| `GET /v1/staging/{id}/audio`, `GET /v1/staging/{id}/artwork`, `POST /v1/staging/{id}/pcm` | The same for a staged item. |
| `GET /v1/sessions?q=&track=`, `GET /v1/sessions/{id}` | Searches played sessions or reads one with its tracks. |
| `GET /v1/staging` | Lists staged items outside the incoming queue. |

Operations take the parameter names that the target revision documents. Review operations take `dry_run` and return a `plan_token`, which applies exactly that review.

| Area | Operations |
| --- | --- |
| Library | `library.backup`, `library.backups`, `library.discover`, `library.entity.list`, `library.files`, `library.folders`, `library.delete`, `library.history`, `library.media.aggregate`, `library.move`, `library.preferences.list`, `library.preferences.update`, `library.refresh`, `library.register`, `library.restore`, `library.tag-copies.repair`, `library.undo`, `library.undo.status`, `library.verify`, `system.check`, `system.volumes` |
| Playlists | `playlist.list`, `playlist.tree`, `playlist.inspect`, `playlist.analysis.status`, `playlist.create`, `playlist.rename`, `playlist.move`, `playlist.rm`, `playlist.reorder`, `playlist.import`, `playlist.export`, `playlist.track.add`, `playlist.track.rm`, `playlist.track.move` |
| Smartlists | `smartlist.catalog`, `smartlist.get`, `smartlist.tracks`, `smartlist.create`, `smartlist.update`, `smartlist.rename`, `smartlist.move`, `smartlist.rm`, `smartlist.convert.preview`, `smartlist.convert` |
| Tracks | `track.list`, `track.inspect`, `track.analysis.status`, `track.analyze`, `track.update`, `track.batch.update`, `track.batch.find-replace`, `track.batch.capitalize`, `track.batch.transform`, `track.genre.merge`, `track.tags.inspect`, `track.tags.lookup`, `track.tags.edit`, `track.tags.update`, `track.metadata.lookup`, `track.metadata.lookup-apply`, `track.rm`, `track.move`, `track.relocate`, `track.duplicate.list`, `track.verify` |
| Covers | `track.artwork.probe`, `track.artwork.apply-album`, `track.artwork.import`, `track.artwork.embed`, `track.artwork.write`, `track.artwork.normalize` |
| Cues, grids and colors | `track.grid.update`, `track.cue.inspect`, `track.cue.set`, `track.cue.clear`, `track.color.list`, `track.color.inspect`, `track.color.update`, `track.color.batch-update`, `track.color.reconcile` |
| Custom tags | `tag.category.list`, `tag.category.create`, `tag.category.update`, `tag.category.move`, `tag.category.mode`, `tag.category.delete`, `tag.value.create`, `tag.value.update`, `tag.value.move`, `tag.value.merge`, `tag.value.delete`, `tag.reconcile`, `tag.playlist.list`, `tag.playlist.create`, `tag.playlist.reconcile`, `tag.playlist.delete`, `track.custom-tags.list`, `track.custom-tags.inspect`, `track.custom-tags.batch-inspect`, `track.custom-tags.update`, `track.custom-tags.batch-update` |
| Sessions and staging | `session.list`, `session.inspect`, `session.import`, `staging.list`, `staging.inspect`, `staging.import`, `staging.rm`, `staging.retry` |

`track.metadata.lookup` looks up the album, genre and year of up to 500 tracks, or of one playlist, through `tag-track` without writing anything. A match counts only when it names the same title and artist. `track.metadata.lookup-apply` saves the picked values after a review with `dry_run`; it keeps filled fields unless `replace_existing` is set, and one undo restores them. `track.tags.lookup` shows what an online match would write into audio files.

The `smartlist.*` operations list the rule fields, create, read, edit, order and remove Smartlists, list the tracks they match and copy one into an ordinary playlist after a review. `POST /v1/smartlists/preview` counts the matches of rules that are still being edited. Rules saved by another program that cannot be edited exactly are shown read-only. Matching counts appear in `playlist.tree`. Renaming, moving or removing a Smartlist keeps its rules as saved, and every write can be undone.

`track.update` accepts the `revision` of an earlier read as `expected_revision`, and `track.batch.update` accepts `expected_revisions`, a map from track ID to revision. Each revision is compared before the edit and again inside the transaction that saves it. When a track has changed or is missing, the edit saves nothing and fails with `track_changed_since_view`.

`track.analyze` finds the BPM, key and beat grid of up to 500 tracks from their audio and needs FFmpeg and FFprobe on PATH. `dry_run` shows what it would write. `dry_run` with `compute` also reads the audio and shows the new values. The server keeps those findings for 30 minutes under `review_id`, so a later review or the final write does not read the same audio again. `exclude` leaves out a track (`5`) or one of its analyses (`5#key`). Each track is saved as soon as it is ready and appears in a `result` event. A cancelled job keeps the tracks it saved, and one undo reverses them.

`track.analysis.status` and `playlist.analysis.status` tell for each track whether a BPM, a key and a usable beat grid are saved, and whether the grid is locked. An unreadable grid counts as missing. A playlist lists its tracks in playlist order and leaves out members that name no track of the library.

`track.tags.edit` and `track.tags.update` do what the commands in [Embedded track tags](#embedded-track-tags) do. Cancelling lets the current file finish and skips the others. For `track.tags.edit` the job then shows `stop_requested`, and `progress.files_written` counts the files with new content.

`library.folders` and `library.files` list the folders, and the audio or image files, below the library's folder and the home's `Music` folder. Hidden names, and links that lead out of those folders, are left out.

PCM and waveform routes need FFmpeg on PATH and answer 503 without it. The server prepares up to 8 files and runs 2 decoders for them at a time. It forgets a prepared file when the file changes or after 2 minutes without a read. Up to 2 waveforms are measured at once, the newest request first. When more than 8 wait, the oldest is refused as busy.

Collection writes run one at a time across all open libraries, in the order they arrive. Reads that arrive after a waiting write run after it.

Differences from the target revision:

- There is no companion access for remote devices yet: `api companion` and its routes are not wired, and those routes answer 404 as unknown operations do. The remote-companion surface is ported and tested separately — browser pairing codes and grants, name normalization, device-request signing and refusal codes, the companion grant's operation allowlist (including the `allow_fetch` mix scope), and the live device enrollment client (enroll, poll, approve, status, set libraries, cancel and remove against the account service, signed with Ed25519 through AWS-LC) — but the live commands and their HTTP/relay server are still ahead.
- `library.restore` checks the backup's databases for damage before the first change. A cancelled restore that has started still finishes, where the target revision stops and needs a recovery.
- `track.tags.edit`, `track.tags.update` and `track.artwork.embed` accept `auto_install: true`, which installs `tag-track` first when it is missing or outdated.
- `track.tags.update` also tags a track whose path is a link, by writing the file the link names. The target revision refuses it.
- A history summary names changed fields in the order of the changed rows' IDs. The target revision uses the order in which SQLite's change log lists the rows.
- Membership edits apply to all requested tracks or none. The target revision keeps the tracks that succeed.
- Every edit of a rating also updates the playlists kept by tags. The target revision skips this for a rating that belongs to a single track of a batch and for a rating sent with an uploaded cover.
- Covers are made with FFmpeg, so their bytes and hashes differ from those of the target revision. An unreadable image is reported before a missing track. An upload that is too large is refused before its track is looked up.
- The tracks of a playlist kept by tags are read-only, as at the target revision. They follow tag, color and rating edits.
- Cancelling stops a queued job or a read. A write that has started finishes, and its job reports what it saved. Writes of file tags stop between files, as at the target revision.
- `playlist.rm` with `identifiers` removes the chosen playlists as one change, even when one chosen playlist is inside another. The target revision reports a failure when the folder has the lower ID, after it has removed them. As there, `force` also removes an excluded playlist that is inside a chosen folder.
- `track.rm` removes all requested tracks or none, and accepts a track named twice. The target revision keeps the removals that succeed.
- `track.move` puts the file back when the collection refuses its new path. The target revision leaves it at the new name. `track.move` of a missing file fails with `resource_not_found`, not `operation_failed`.
- `track.relocate` changes all paths together, also when the old and new prefixes overlap. The target revision fails when one track's new path is another's old one.
- Messages that name a path under the home folder write it as `~`.
- A Rekordbox document with text between its elements, a `DOCTYPE`, a repeated attribute or a rating outside the scale is refused. The target revision accepts them. It refuses a byte order mark or another declared encoding, which this build accepts.
- A failed job has no `result`, except `track.analyze`, which lists the tracks it wrote before it failed or was cancelled.
- `track.analyze` and `library.verify` report the progress of each track or playlist. Other jobs report only `queued`, `phase_start` and their final event. A write also reports the steps of its safety copy.
- A request for several byte ranges gets the whole file, and `bytes=-0` gets 416. A range over 4 MiB and a file over 256 MiB are sent without `Content-Length`. Media types come from a fixed list instead of the system's.
- A waveform or a PCM page that a client stops waiting for is still finished. The target revision measures one waveform at a time, in the order of the requests. `HEAD` on a waveform reports a length of zero.
- A command that is given unknown words or lacks a required option or argument exits 1 with the target revision's wording.
- At most 16 jobs run at the same time. Others wait in the queue.
- Messages for malformed JSON, wrong parameter types and file system errors use different words with the same error codes. Parameter names are case-sensitive.
- The first cue of a track without beat data takes the track's length from its saved header, or decodes the audio with FFmpeg, and saves it as an unprepared beat grid.
- Staged items name collection tracks with the same bytes or the same artist and title, or that sound alike by acoustic fingerprint. Length, bitrate, genre and year that a manifest leaves out are read with FFprobe when it is on PATH.
- `/v1/libraries/{key}` without a further path answers 404 without a redirect.
- A broken percent escape anywhere in an address answers a plain `400 Bad Request` without the API's headers or error body. The HTTP library refuses it while it reads the request line.
- A malformed `Host` header, oversized headers and a chunked body over 2 MiB are refused before the API adds its own headers and error body.

## SQLite access

The SQLite program does all database work. Within one command or API job, reads of a database share one read-only `sqlite3` process, which ends with the job or when its parent dies. Each transaction runs in a process of its own, which receives the whole transaction at once, so it cannot write on behalf of a job that ended. Copies for backups and history are made in one process for all databases of a folder, checked, and flushed together.

Blood's own SQLite file reader, `bsqlite`, is not used. It refused 21 of 72 query shapes that this CLI sends, among them recursive queries.

## Write safety

Close Engine DJ Desktop before applying a write. The CLI checks again before snapshotting and committing. An unknown status blocks writes. Apply obtains a per-library Blood edit lock and uses SQLite to compare the database identity, entity identity and recorded values in the write transaction. Desktop and other tools do not share this advisory lock. While evaluating the build, keep other writers closed.

Each edit first takes an automatic backup under `.engine-cli/backups/`. It covers the databases and the color, tag and import stores and leaves out artwork, which the history entry covers when an edit changes it. `library backup --list` shows it as `automatic`. An edit that changes nothing still leaves its backup. `--no-backup` skips the backup and retains Desktop protection and history.

Playlist removal leaves tracks and audio in place. It refuses stale references, ambiguous paths and membership links between playlists in the affected hierarchy before writing. It also refuses stale Smartlist links and pending repair journals. `library smartlist-repair preview` reviews a repair, and `library smartlist-repair recover` rolls back an interrupted one.

## History and undo

Every command and API operation that writes to the library records an entry in `.engine-cli/history`. An entry holds copies of the library's databases from before and after the write, a summary, the changed rows, and the `history_source` and `group_id` labels of an API request. The Go CLI uses the same format, so each CLI lists and undoes the other's entries. A refused write that changed nothing leaves no entry. Neither does adding, moving or removing playlist tracks that are already in place.

An undo restores only the rows and fields the operation changed and keeps unrelated later edits. It is an entry of its own and can be undone.

| Later edits | Result |
| --- | --- |
| Other fields or rows | The undo applies and keeps them. |
| The same values | The undo stops with `undo_conflict` and changes nothing. |
| The same values, with `--keep-later` | The later values stay and the rest is undone. |
| The same values, with `--force` | The undo replaces the later values. |

`library undo ID --dry-run` lists what the undo changes, the later edits it meets and a plan token. Repeat the command with `--plan-token TOKEN` instead of `--dry-run` to apply exactly that review, keeping the later edits it showed. If the library or its history changed since, the undo stops with `undo_plan_stale`. To leave out a row or a field, pass its selector from the review to `--exclude`, both in the review and when applying. Repeat the option for several selectors.

A write that was interrupted, for example by a power loss, leaves an entry without a result. Every other write then stops with `history_recovery_required`. Review the interrupted entry with `--dry-run` and recover it with `library undo ID --force`. The recovery also deletes half-written copies that the write left beside its files.

An entry of a file move names the old and the new path and holds no copy of the audio. Its undo moves the file back and stops if the file changed or if another file has its old name. An entry of a deletion holds a copy of the audio, so it takes as much space as the file.

## Track files

`track rm` leaves audio in place unless you add `--delete-file`. It then deletes a file only if no remaining track and no other known library uses it, also not through a link. The result tells what happened to each file:

| Result | Meaning |
| --- | --- |
| `deleted` | The file is gone. Undo brings it back. |
| `shared` | Another track or library uses the file, so it stays. |
| `unverified` | A known library or a stored path could not be read, so the file stays. |
| `missing` | There was no file. |
| `not_deleted` | The file changed during the removal, is not a regular file or could not be saved for undo, so it stays. |

The custom tags, color, cues and beat grid of a removed track go with it. Undo restores them.

`track move` puts the file into `DESTINATION` if that is a folder or ends with `/`, and otherwise gives the file that name. It creates missing folders. A new name on another drive gets a checked copy before the old file is removed. If a file already has the new name, a move without a review replaces it and keeps it for undo. A reviewed move refuses it, and also refuses a file that another known library uses.

`track relocate --from OLD --to NEW` replaces a path prefix and accepts Windows and Unix paths on either side. `--search-root FOLDER` looks for files that are missing at their stored path, by name and size. Limit both with `--tracks`. A review marks new paths without a file (`not_found`) or with a file of another size (`size_differs`), and applying that review skips them unless you add `--include TRACK`. A search that finds several files which fit equally well marks the track `ambiguous` and always skips it. `--exclude TRACK` leaves out a track. Without a review, a prefix is replaced for every matching track.

Review any of the three with `--dry-run` and apply exactly that review with `--plan-token TOKEN`. The target revision offers these reviews, and searching a folder, only in its API. It cannot undo a change of only upper and lower case in a file name.

## Track colors

Both color commands read the Go CLI's library-local color database. They resolve colors by stored origin, show the same revision as Go, and leave the database and unavailable assignments intact. If the color database is absent, they report an empty list or an unassigned track.

## Saved hot cues

Inspect a track by positive local ID, a unique stable reference, or its exact stored path. Supply the inspected `--revision` to confirm the saved state for either edit. Slots are case-insensitive A–H. Set accepts finite nonnegative seconds through the track's stored extent, a `#RRGGBB` color and an optional name of at most 255 UTF-8 bytes. Both edits accept `--dry-run` for read-only validation and return the predicted revision. A changed apply reports an undo ID. Repeating an edit that leaves the decoded cue payload identical creates no snapshot or receipt.

The transaction updates `quickCues`, and `beatData` only for the first cue of a track without beat data. Engine's standard trigger updates the track edit timestamp. The main cue, other slots, loops, beat data and other performance columns are preserved. The Go and Blood compressors can produce different bytes for the same markers. The revision reported by either CLI describes the bytes saved in the selected collection.

## Batch track metadata

Select 1–500 positive local IDs, stable references from a registered library, or exact stored paths. Duplicate selectors resolve to one row in first-seen order. A missing or ambiguous selector blocks the batch, and a review names it under `unresolved`. Use `--dry-run --json` and then repeat the selection and edit options with the returned `--plan-token`. Blood tokens are specific to this build and library. `update` also applies without a token unless it changes covers. The other commands always need one.

`update` accepts title, artist, album, genre, comment, label, composer, remixer, year, rating and key. A title must contain non-whitespace text. Other text fields can be empty. Year is 0–9999, where 0 clears it, rating is 0–5 stars and `--key none` clears the key. A value that a track already shows is no change.

Covers need FFmpeg on PATH. `--artwork FILE` accepts a PNG, JPEG or GIF image of at most 8 MiB and 40 megapixels. The image is cropped to a square and saved as a 1400×1400 JPEG in the library's `Artwork` folder and a 256×256 copy in the database. Audio files stay unchanged. Undo restores the earlier cover and removes the file that the edit added.

Over the API, `track.batch.update` takes the image as base64 text in `artwork_image`. `tracks` holds values of single tracks, which take precedence over the shared ones, and `exclude` leaves tracks out. A `baseline` in `tracks` states the values that a suggestion was based on, and the review shows which of them have changed since.

The other commands rewrite the text a track already has. Select up to eight text fields with repeated or comma-separated `--fields`. Stored NULLs stay NULL. A value can hold 1 MiB and one edit can read and write 16 MiB.

- `find-replace` takes `--find TEXT --replacement TEXT`, with an explicit empty replacement to delete matches. With `--mode regex`, find and replacement use Blood's native regex syntax, including numbered and named captures. For example, `--find '^(.+) \(Live\)$' --replacement '$1'` removes a trailing ` (Live)`.
- `capitalize` takes `--recipe` and an optional `--language` such as `tr`, `nl`, `el`, `lt` or `af`. `upper`, `lower` and `title` follow Unicode 17. `smart_title` keeps short words such as "of" in lower case and known acronyms in capitals. `fix_case` does the same, but only for text that is entirely in capitals or entirely in lower case.
- A review that would empty a title cannot be applied until that change is left out with the API's `exclude`.

`transform` takes `--steps` as a JSON list and runs the steps in order:

| Step | Members |
| --- | --- |
| `{"kind":"find_replace"}` | `fields`, `find`, `replacement`, `mode`, `match_case`, and `trim_spaces` to clean up after a replacement |
| `{"kind":"trim_spaces"}` | `fields` |
| `{"kind":"capitalize"}` | `fields`, `recipe`, `language` |
| `{"kind":"split_artist_title"}` | `separator` (default ` - `, which also matches an en or em dash) and `only_empty_artist` (default `true`) |

`transform` skips a change that would empty a title or an artist and applies the rest. `--exclude` leaves out more, as a JSON list of `{"track_id":1,"field":"title"}`. Without a field, it leaves out the whole track. `--keep-as-written-add` and `--keep-as-written-remove` edit the spellings that `smart_title` and `fix_case` keep, such as "deadmau5". The library saves up to 2,048 of them in `.engine-cli/keep-as-written.json`, which the target revision reads too. The edit's undo also restores that list.

The API's `track.genre.merge` replaces up to 128 exact genre values with one in the whole library. It has no command, as at the target revision. A language that has no rules of its own uses the neutral ones. The target revision refuses language codes that are not registered.

A changed apply requires Desktop to be closed. It rechecks selection and exact preimages under the SQLite writer lock and commits the changed collection fields and native edit timestamps together. Artwork, audio, performance data and other rows stay in place. `--no-backup` skips the automatic backup and retains history and Desktop protection.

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

A changed apply creates a safety snapshot by default and returns an operation ID. An unchanged edit skips the write. Blood and Go can compress the same grid to different bytes.

## Library backup and restore

The default parent for `library backup` is `<lib-dir>/.engine-cli/backups`. A backup is a `backup_*` folder in the Go build's format, and each build lists, reviews and restores the backups of the other. It holds the databases in `Database2` and at the root, the artwork cache, the color, tag and import stores, and `backup.json` with the label, the reason and the latest history entry. A label has one line of at most 120 characters. SQLite online backup includes committed WAL data. Each database is captured independently.

`library backup --list` shows the newest backup first with its size, its kind and its label. Backups that edits take are `automatic`. The API's `library.backups` also names the edit that an automatic backup precedes, and the size of the audio that history keeps for undo.

`library restore BACKUP --dry-run` reviews a restore without changing the library. It counts the databases and artwork files, lists the later changes that the restore rolls back, counts the newer artwork that stays, and names the companion stores that the backup lacks and the restore removes. Apply the review with `--plan-token TOKEN`. The restore refuses the token when the backup or the library changed after the review. Without a token it applies at once. Audio files never change.

A restore requires Desktop to be closed and an explicit `--lib-dir`. It checks every database copy for damage before it changes the first file, takes an automatic backup unless `--no-backup` is set, and records one history entry. `library undo ID` reverses it. A restore that has started runs to its end, also when it is cancelled. If the process dies halfway, further edits are refused until `library undo ID --force` recovers the library.

Runtime checks exercised the actual released Go executable and the Blood build on synthetic SQLite data. Guarded native tests cover playlist order and origin resolution, stale reviews, Desktop refusal, atomic membership writes, backups, conflict-checked undo, reviewed and interrupted restores and DJTools-backed cue reads. Compiled macOS fixtures also exercised committed WAL, backups and restores in both directions between the builds, and the undo of each other's restores. The native Blood 0.0.28 runner provides no statement coverage report. The released Go baseline host collector reported 39.27% aggregate coverage against the existing 90% gate. That result does not certify this preview. Opening modified libraries in Engine DJ Desktop remains unverified.

## Released commands still missing

`api companion`, `api companion remote` and `api companion version`, which give remote devices access to the server. Their protocol surface — browser pairing codes and grants, the name/device signing and refusal codes, the companion grant's operation allowlist (including the `allow_fetch` mix scope), the control-line protocol, and the live device enrollment client (enroll, poll, approve, status, set libraries, cancel and remove, signed with Ed25519 through AWS-LC) — is ported under guarded native tests, but the commands themselves and their loopback/relay server are not yet wired.

## Commands that submit an API operation

The queue commands (`intake ...`, `intake watch ...`), `library create`, `library prune`, `library smartlist-repair preview`/`apply`/`recover`, `playlist tree`, `track add`, `track suggest`, `track artwork embed`/`import`/`normalize` and the helper installation commands run the API operation of the same name in this process. `--json` prints the operation's result; without it the queue, watch, repair, cleanup, artwork cropping, playlist tree and `track add` commands print text, and the others print indented JSON.

`track suggest` prints each batch of up to 25 tracks as it finishes, as text or as one `--json` record, and saves no report. Reports are kept for runs started through the API.
