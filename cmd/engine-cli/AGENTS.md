# Engine CLI commands

## User-facing output

- **Distribution for Non-Technical Users:** `engine-cli` is distributed for non-technical users (working and bedroom DJs, music collectors). All installation instructions, CLI outputs, error messages, and documentation must remain straightforward, accessible, and actionable without requiring developer knowledge. Pre-compiled binaries are the primary release and distribution vehicle.
- **Output Formatting & No Decorative Headers:** All CLI output must be plain text without emojis across all modes and logs. Static decorative title headers (e.g. `=== ... ===`) are prohibited; output meaning must be obvious directly from the structured content lines.
- **ASCII Tree Rendering:** All tree and hierarchy views (such as playlist listings) must render using standard ASCII tree characters (`├── `, `└── `, `│   `), with each node on a single line formatted as `<title> [id:<id> tracks:<trackCount>]`.
- **Agent Mode (`AGENT=1`):** When the `AGENT=1`, `AGENT=true`, or `AGENT=yes` environment variable is present, commands output compact, token-conservative key-value pairs or simple indented bulleted lists (e.g. for `playlist list`) without interactive noise, multi-byte Unicode tree symbols, or formatting banners.
- **No Stack Traces in Output:** User-facing output and error messages must never expose raw stack traces, Go panic dumps, or internal runtime frames.

## Go command tree and maintained skill

- **Maintained CLI Skill:** Keep `skills/engine-cli/SKILL.md` and its linked command references synchronized in the same change as public commands, aliases, arguments, flags, defaults, environment variables, output and recovery behavior. Use cobra-help-tree's native `SkillSource` and `SkillOmissions` integration; the executable prints installation instructions rather than embedding or loading repository Markdown. Run the maintained-skill drift test when changing the command tree.
