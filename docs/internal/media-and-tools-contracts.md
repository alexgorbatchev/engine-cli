---
created_on: 2026-12-26 05:23
last_modified: 2026-12-26 05:23
status: current
---

# Media, analysis, and managed tools contracts

Reference for contributors changing managed external tools, LLM suggestions, audio/artwork processing, embedded tags, track upgrades, audio analysis, beat grids, or waveforms.

## Managed tool dependencies

- Install, update, and verify `fetch-track`, `fetch-mix`, `tag-track`, and `agent-ask` (Engine tool ID `agent-ask-cli`) through `github.com/alexgorbatchev/godeps/v2`; never call a tool's own updater.
- `internal/acquire/requirements.go` owns minimum versions and release repositories. Managed releases live in `$XDG_DATA_HOME/engine-cli/bin`.
- At startup and after installation, use a `godeps` manager containing every tool requirement to select satisfying copies. Satisfying external copies retain precedence; a satisfying managed copy replaces an outdated or unreadable external copy. Because the managed bin directory is shared, promoting it for one tool also promotes the other managed executables.
- Ordinary version checks must not mutate process-wide `PATH`.
- Running a missing or outdated tool fails with `tool_unavailable` or `tool_outdated` unless the request sets `auto_install`, which installs or updates it through `godeps` first; install failures use `tool_install_failed`.
- Rely on `godeps` for version parsing; it never lets an unreadable version satisfy a requirement. When `godeps` lacks behavior or misbehaves, fix and release `godeps` rather than working around it here.
- **Release checks:** `tools inspect --check-updates` and HTTP `tools.inspect` with `check_updates:true` add official website links and available upstream versions to the shared dependency report. Release checks are read-only; per-tool lookup failures retain installed-version observations and do not invalidate dependency readiness. The UI always enables supported `auto_install` parameters, including retries of saved acquisition requests.

## LLM integration and metadata suggestions

- Use the managed `agent-ask-cli` executable (minimum version owned by `internal/acquire/requirements.go`) with its native harness request interface and existing Claude Code or Codex authentication. Align cleanup CLI/API options with `agent-ask-cli`; do not introduce provider API keys or compatibility adapters.
- `track suggest` / HTTP `track.suggest` accept explicit track or playlist identifiers through shared CLI/API behavior, send selected metadata with a cleanup prompt to the LLM, and return identifiable title/artist suggestions for user review.
- Generating suggestions is read-only; never apply suggestions automatically.
- Emit each validated batch immediately through CLI output and API result events; retain completed suggestions in job status and returned reports when later work fails or is cancelled. Never discard completed batches.

## Audio, artwork, and embedded tags

- **Zero transcode policy:** Any audio tag or artwork update via `ffmpeg` must pass `-c:a copy` to preserve bitstreams byte-for-byte without lossy-to-lossy re-encoding.
- **1:1 square artwork:** Embedded and cached album art in Engine DJ must always be 1:1 square—1400×1400 for high-res cache images and 256×256 for thumbnail BLOBs—with SHA-1 hash tracking.
- **Embedded tag edits (`track.tags.update`):** Never look metadata up online unless the request sets `lookup: replace`. Without it, `tag-track` runs with `--no-lookup`, only supplied fields change in the file, and a collection row updates only the matching columns plus supplied artwork. Only a lookup write lets the row follow the whole file. Tag and artwork writes replace the file in place through `publishInPlace`: a verified temporary copy in the same folder takes the original's mode and owner and renames over it, so the stored path and file name never change and no `-upgraded-` copy remains; history keeps the original bytes for undo.

## Quality verdict and track upgrades

- **Quality verdict:** Fetch Track's verify verdict decides whether audio meets a minimum: the measured cutoff reaches it and, for codecs whose cutoff does not reflect quality (Opus below 145 kbps at minimums of 19 kHz and above), the average bitrate reaches the codec's floor. Pass `meets_minimum`, `low_quality_reasons` codes, and the fields that explain them through `track.verify` and fetch results unchanged; never recompute the verdict in Engine.
- **Track upgrades (`track upgrade`):** Use Fetch Track CLI to acquire replacement audio and preserve the original track's curated metadata. Every replacement must measure at least 16 kHz.
- A file meets the bar when Fetch Track's verdict passes at the request's `min_bandwidth_khz` (default 19 kHz); verify the original against that same minimum.
- `decideUpgrade` takes each file's bar as an input, and `meetsUpgradeBar` is the only place that decides it, for both files, from the verdict; a missing verdict or one judged against another minimum fails the upgrade.
- Decision rules:
  - A replacement that meets the bar beats an original that does not at any length, and is refused when only the original meets it.
  - When both meet the bar, only a replacement more than 1 s longer wins.
  - When neither meets the bar, a file whose only low-quality reason is `bitrate_below_minimum` (`failsOnlyBitrateFloor`) counts as equal in quality to the other, so only a replacement more than 1 s longer wins; otherwise a replacement at least 0.5 kHz higher wins at any length, one at least 0.5 kHz lower is refused, and otherwise only one more than 1 s longer wins.
- Every same-length decision—including any reported same-length flag—goes through `sameUpgradeLength` (`upgradeLengthTolerance`, 1 s), comparing durations at `ffprobe`'s microsecond resolution. Replacing a radio edit with an extended mix is intended upgrade behavior.

## Track analysis and beat grids

- **Track analysis:** `bin/engine-cli track analyze <tr|id|path...> [--bpm] [--key] [--grid] [--missing-only] [--bpm-range <range>]` and HTTP `track.analyze` analyze 1–500 tracks; `track add --analyze` and HTTP `track.add`/`staging.import`/`intake.import` with `analyze:true` analyze added tracks.
- Analysis lives in `internal/analysis` (tactus tempo and mixedkey key candidates over 30-second windows; beat phase, bar phase, and tempo-change segments fitted here) and grid storage in `internal/beatgrid` through `djtools`' native `BeatData` codec.
- Write each track in its own transaction after the per-write Desktop guard:
  - Keep a saved grid's sample rate.
  - Write analyzed grids to both vectors (default and current).
  - Update `trackData`'s key only when `trackData` already exists.
  - Store a written grid's tempo as the track BPM.
  - Respect `isBeatGridLocked` (edits and saves refuse locked grids with `beatgrid_locked`).
  - Never set `isAnalyzed`.
- Failed or cancelled runs still report the tracks they wrote. Per-track failures are result outcomes with stable codes, not job failures.
- **Beat-grid edits:** `POST /v1/tracks/{id}/beatgrid/edits` computes one edit (shift, bar shift, downbeat, scale, tempo, marker add/move/remove, tap, reset) on a supplied draft or the saved grid without writing. `bin/engine-cli track grid update <tr|id|path>` and HTTP `track.grid.update` save the adjusted grid and matching BPM with snapshots and undo, keeping the default grid. Every edit keeps tempos within Engine's 30–250 BPM range.

## Waveforms

- **Stored overview waveforms:** HTTP `GET /v1/tracks/overviews?ids=` returns overview waveforms Engine DJ stored in `PerformanceData.overviewWaveFormData` for 1–500 tracks in request order, decoded in `internal/performance` as Engine 5.1.0 reads them (Qt-compressed counts, samples per entry, three-byte entries; the smaller count wins). Per-track outcomes use `track_not_found`, `overview_unavailable`, or `invalid_overview`. The read never builds, repairs, or writes overviews; Engine builds them when it analyzes or loads a track.
- **Measured waveform levels:** HTTP `GET /v1/tracks/{id}/waveform` decodes a track once with the companion's FFmpeg and returns Engine's three band levels per block (`internal/waveform`) so a browser on a slow connection draws the deck waveform without downloading the audio. The arithmetic matches Engine UI's builder bit for bit: keep the explicit `float32()` conversions (which prevent compiler FMA fusion), and regenerate the golden levels from that builder if it changes; a changed measurement also requires a new `waveformRevision`. One measurement runs at a time through `pcm.Store.Stream`, which never takes a playback decoder.
