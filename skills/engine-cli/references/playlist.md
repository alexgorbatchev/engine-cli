# Engine CLI playlist command reference

- `engine-cli playlist`

- `engine-cli playlist create <name>`. Flags: `--folder` (bool, default `false`); `--parent, -p` (string, default empty); `--tracks` (stringSlice, default `[]`).

- `engine-cli playlist export [<id|ref>]`. Flags: `--dry-run` (bool, default `false`); `--encoding` (string, default empty); `--folder` (string, default empty); `--identifiers` (stringSlice, default `[]`); `--json` (bool, default `false`); `--name` (string, default empty); `--path` (string, default empty); `--path-mode` (string, default empty); `--plan-token` (string, default empty); `--skip-unavailable` (bool, default `false`); `--source` (string, default empty); `--tracks` (stringSlice, default `[]`).

- `engine-cli playlist import <path>`. Flags: `--dry-run` (bool, default `false`); `--encoding` (string, default empty); `--json` (bool, default `false`); `--name` (string, default empty); `--parent` (string, default empty); `--plan-token` (string, default empty); `--skip-missing` (bool, default `false`); `--unique-name` (bool, default `false`).

- `engine-cli playlist inspect <id...>`. Flags: `--json` (bool, default `false`).

- `engine-cli playlist list`

- `engine-cli playlist tree`

  Each smart playlist renders as `<title> [smartlist:<uuid>]`, with ` read-only` added when Engine DJ would not edit its rules. Agent mode reports each unplaced smart playlist as `unplaced_smartlist: uuid=<uuid> code=<code>`.

- `engine-cli playlist move <id>`. Flags: `--before` (string, default empty) (Insert before a destination sibling playlist identifier or `smart:<UUID>`; omitted appends after all siblings); `--to` (string, default empty).

  Atomically updates ordinary and Smartlist sibling links, preventing circular loops. `--before` accepts an ordinary playlist identifier or `smart:<UUID>` for a Smartlist in the destination folder. Omitting it appends after all siblings, including trailing Smartlists. Smartlists themselves remain read-only; their rule bytes are preserved. The protected mutation pipeline snapshots the library and supports exact Undo.

- `engine-cli playlist rename <pl|id> <name>`. Flags: `--json` (bool, default `false`).

- `engine-cli playlist reorder <id|ref>`. Flags: `--descending` (bool, default `false`); `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--plan-token` (string, default empty) (Apply the exact reviewed plan; required without `--dry-run`); `--view` (int64Slice, default `[]`).

  Move selected displayed rows to a gap in the saved playlist order. Rows and gaps are zero-based; the gap after the final row equals the displayed row count. Review with `--dry-run`, then repeat the same selection and view with `--plan-token`. Filtered views preserve hidden memberships; `--descending` describes a reversed saved-order view.

  Apply is Desktop-protected, creates one safety snapshot and undo record, and rejects a stale review. The displayed view must follow saved order or its reverse; unrelated column sorts are invalid.

  - `--drop` (int; default `0`; required): Zero-based insertion gap before a row, or the gap after the last row.
  - `--rows` (intSlice; default `[]`; required): Selected zero-based displayed row indexes; repeat or separate with commas.

- `engine-cli playlist rm <id>`. Flags: `--force, -f` (bool, default `false`).

- `engine-cli playlist track`

- `engine-cli playlist track add <id> <id|path...>`

- `engine-cli playlist track move <src-id> <dst-id> <id|path...>`

- `engine-cli playlist track rm <id> <id|path...>`
