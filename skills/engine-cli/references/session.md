# Engine CLI session command reference

- `engine-cli session`

- `engine-cli session import <id>`. Flags: `--dry-run` (bool, default `false`); `--json` (bool, default `false`); `--name` (string, default empty); `--parent` (string, default empty); `--plan-token` (string, default empty); `--play` (stringArray, default `[]`) (Select a play as `session:position`. Repeat in playlist order); `--skip-missing` (bool, default `false`).

  Review first with `--dry-run`, then apply with the same selection and `--plan-token`. Without `--play`, each track
  keeps its first play and missing tracks block import until you review with `--skip-missing`. With `--play`, list
  the available plays in playlist order, using at most one play per track. Plays can come from multiple sessions.
  Without `--name` the playlist takes the session's title, numbered like Engine DJ's import when taken.
  Close Engine DJ first. One undo removes the playlist.

- `engine-cli session inspect <id>`. Flags: `--json` (bool, default `false`).

- `engine-cli session list`. Flags: `--json` (bool, default `false`).
