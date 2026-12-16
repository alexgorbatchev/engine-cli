# Engine CLI ai command reference

Run `engine-cli ai list --json` to obtain current provider identifiers, then pass an exact returned identifier to `ai inspect`. These commands inspect provider availability and configuration; they do not configure credentials or perform collection edits.
- `engine-cli ai`

- `engine-cli ai inspect <provider>`. Flags: `--json` (bool, default `false`).

- `engine-cli ai list`. Flags: `--json` (bool, default `false`).
