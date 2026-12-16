# Engine CLI tag command reference

Category/value IDs are opaque UUIDs returned by `tag category list --json`; `<name>` is a name, never an ID selector. Names are trimmed, normalized to NFC, limited to 100 Unicode code points and reject control characters. Names must be unique ignoring case across categories, or within a value's category. Mutations require the current global revision, including create. A stale revision requires reloading the taxonomy and reviewing again.
List output includes categories, their values, current live assignment counts, the global revision and unavailable-track count. `--json` emits the structured result instead of the human summary. Create/rename returns the ID, new revision and whether it changed. Delete previews expose affected tracks, removed assignments/values and an exact plan token; apply must retain the revision, target and token. Counts include stored assignments even when their origins are unavailable, while affected-track counts include currently present origins. Reconcile removes only explicitly reviewed unavailable assignments. These writes use protected companion storage with snapshot and undo; browsing never creates or prunes it. Categories and values list in their saved order, which `move` changes; new ones go last. A single-choice category (`mode single`) holds at most one value per track: adding one of its values replaces the track's other value in a batch update (reported as `replaced`), assigning two is refused with `tag_single_conflict`, and switching a category to single is refused with `tag_mode_conflict` while any track holds two of its values.
- `engine-cli tag`

- `engine-cli tag category`

- `engine-cli tag category create <name>`. Flags: `--json` (bool, default `false`); `--revision` (string, default empty).

- `engine-cli tag category delete <id>`. Flags: `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--plan-token` (string, default empty); `--revision` (string, default empty).

- `engine-cli tag category list`. Flags: `--json` (bool, default `false`).

- `engine-cli tag category mode <id>`. Flags: `--json` (bool, default `false`); `--mode` (string, default empty); `--revision` (string, default empty).

- `engine-cli tag category move <id>`. Flags: `--before` (string, default empty); `--json` (bool, default `false`); `--revision` (string, default empty).

- `engine-cli tag category update <id>`. Flags: `--json` (bool, default `false`); `--name` (string, default empty); `--revision` (string, default empty).

- `engine-cli tag playlist [command]` Subcommands: `create`, `delete`, `list`, `reconcile`.

- `engine-cli tag playlist create <name>`. Flags: `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--query` (string, default empty); `--revision` (string, default empty).

- `engine-cli tag playlist delete <id>`. Flags: `--json` (bool, default `false`); `--keep-playlist` (bool, default `false`).

- `engine-cli tag playlist list`. Flags: `--json` (bool, default `false`).

- `engine-cli tag playlist reconcile`. Flags: `--id` (string, default empty); `--json` (bool, default `false`).

- `engine-cli tag reconcile`. Flags: `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--plan-token` (string, default empty); `--revision` (string, default empty).

- `engine-cli tag value`

- `engine-cli tag value create <name>`. Flags: `--category` (string, default empty); `--json` (bool, default `false`); `--revision` (string, default empty).

- `engine-cli tag value delete <id>`. Flags: `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--plan-token` (string, default empty); `--revision` (string, default empty).

- `engine-cli tag value merge <id>`. Flags: `--into` (string, default empty); `--revision` (string, default empty); `--dry-run` (bool, default `false`); `--plan-token` (string, default empty); `--json` (bool, default `false`).

  Fold a duplicate or misspelled value into the value it was meant to be: review with `--dry-run`, then apply the same options with the review's `--plan-token`. Both values must belong to one category (`tag_merge_invalid` otherwise). Tracks that already hold `--into` keep one assignment. Apply is Desktop-protected, snapshotted and one undoable change; a changed impact requires a new review (`tag_plan_stale`).

- `engine-cli tag value move <id>`. Flags: `--before` (string, default empty); `--json` (bool, default `false`); `--revision` (string, default empty).

- `engine-cli tag value update <id>`. Flags: `--json` (bool, default `false`); `--name` (string, default empty); `--revision` (string, default empty).
