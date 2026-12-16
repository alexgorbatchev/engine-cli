# Engine CLI staging command reference

Use IDs returned by `staging list`; they identify staged items, not collection track IDs. Inspect a mix to select its child items and review ready/failed states. List/inspect are reads; retry can run acquisition/downloads, import installs selected audio into the collection, and rm discards the selected staged items under undo history. Import does not silently import failed items. `--to-playlist` is an existing playlist ID. Results are human summaries by default or structured data with `--json`; partial acquisition failures can retain completed staging items. Inspect those states before retrying.
- `engine-cli staging`

- `engine-cli staging import <ids...>`. Flags: `--json` (bool, default `false`); `--to-playlist` (string, default empty).

- `engine-cli staging inspect <id>`. Flags: `--json` (bool, default `false`).

- `engine-cli staging list`. Flags: `--json` (bool, default `false`).

- `engine-cli staging retry <id>`. Flags: `--auto-install` (bool, default `false`); `--json` (bool, default `false`).

- `engine-cli staging rm <ids...>`. Flags: `--json` (bool, default `false`).
