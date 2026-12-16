# Engine CLI tool command reference

`<tool>` selects `fetch-track`, `fetch-mix`, `tag-track` or `agent-ask-cli`; inspect it first to discover its current version and dependency names. Inspect is read-only. `tool upgrade` installs a missing managed tool or updates an installed one. Dependency install/update may also download executables. The empty `--dependencies` list selects all dependencies rather than none. `agent-ask-cli` does not expose dependency management here; configure Claude Code or Codex directly. Human output summarizes the returned data; `--json` prints the structured result. Missing, outdated or failed installation results require resolving the reported tool/dependency problem, not retrying an unrelated collection write.
- `engine-cli tool`

- `engine-cli tool dependencies`

- `engine-cli tool dependencies inspect <tool>`. Flags: `--json` (bool, default `false`).

- `engine-cli tool dependencies install <tool>`. Flags: `--dependencies` (stringSlice, default `[]`); `--json` (bool, default `false`).

- `engine-cli tool dependencies update <tool>`. Flags: `--dependencies` (stringSlice, default `[]`); `--json` (bool, default `false`).

- `engine-cli tool inspect <tool>`. Flags: `--json` (bool, default `false`).

- `engine-cli tool upgrade <tool>`. Flags: `--json` (bool, default `false`).
