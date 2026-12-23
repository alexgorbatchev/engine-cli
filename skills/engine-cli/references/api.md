# Engine CLI api command reference

- `engine-cli api`

- `engine-cli api serve`. Flags: `--allow-origin` (stringSlice, default `[]`); `--library` (stringArray, default `[]`); `--port` (int, default `8787`); `--state-db` (string, default empty).

  GET /v1/libraries returns opened libraries with optional `track_count`: the fresh
  collection size, including zero for an empty collection. An unreadable collection
  omits the count; clients must distinguish that from zero. POST /v1/libraries
  returns the same count when opening explicit paths.

  Job responses include genuine UTC `created_at`, optional scheduler-admitted `started_at`, and terminal `finished_at` timestamps. Queued cancellation has no start time. `parameters` preserves supplied catalog-admitted inputs; `parameters_omitted` names fields withheld because they contain capability tokens, credential-related keys, or URLs with user information, query strings or fragments. Filtering never changes execution inputs.

  Both API modes accept `--browse-music-folder` (stringArray, default `[]`) and `--approve-browse-volume` (stringArray, default `[]`) for Import & export path browsing. Use canonical absolute paths on the Engine computer. Remote browsing additionally requires explicit `allow_browse` approval through the companion's private control pipe. See the [browse API contract](https://github.com/alexgorbatchev/engine-cli/blob/main/docs/http-api.md#approved-import-and-export-locations).

- `engine-cli api companion --origin <https-origin> --library <path>`

  Start the paired local API for a hosted browser.

  Run `engine-cli api companion version` to read the Engine CLI release and protocol major before opening a library.

  - `--require-protocol` (int) requires the given protocol major before opening any libraries. Omit it to skip the version check.
  - `--desktop-version` (string) reports the controlling application's release to the approved browser origin.
  - `--ffmpeg` (string; default ``) names the full path of the FFmpeg that decodes playback. Omit it to use `ffmpeg` on PATH.

  Launch as a desktop child process and keep its stdin and stdout private. Read the bound loopback URL and available library keys from the `ready` event. Issue a one-use code after local approval of a library and its access level. Codes last five minutes and browser grants last twelve hours. Revoke a grant through stdin. Closing stdin shuts down the listener and invalidates all grants. Use the [companion pairing contract](https://github.com/alexgorbatchev/engine-cli/blob/main/docs/companion-pairing.md) for control messages, browser headers, allowed operations, and error codes.

  - `--library` (stringArray; default `[]`) opens an existing library. Required and repeatable.
  - `--origin` (string; default ``) sets the exact HTTPS origin of the hosted UI. Required.
  - `--port` (int; default `0`) selects the loopback port. Zero requests an available port.
  - `--state-db` (string; default ``) overrides the persistent library preferences database in the XDG state directory.

- `engine-cli api companion remote --origin <https-origin> --library <path>`

  Enroll this computer with the account service of a hosted app and answer that account's requests for approved libraries. Launch it as a desktop child process and keep its stdin and stdout private. It connects out and opens no listener. Closing stdin stops remote use and keeps the enrollment. The `ready` event lists the libraries that can be approved. Send `status`, `enroll`, `poll`, `approve`, `libraries`, `cancel` or `remove` as one JSON object per line. Approve only after the person confirms the account that `poll` returned. The private key stays in a file beside the state database and never appears in output. Use the [remote access contract](https://github.com/alexgorbatchev/engine-cli/blob/main/docs/companion-remote-access.md) for messages and error codes.

  - `--ffmpeg` (string; default ``) sets the full path of the FFmpeg that decodes playback. Without it, `ffmpeg` on `PATH` is used.
  - `--library` (stringArray; default `[]`) offers an existing library for approval. Required and repeatable.
  - `--origin` (string; default ``) sets the exact HTTPS origin of the hosted app. Required.
  - `--state-db` (string; default ``) overrides the library preferences database. The credential is kept beside it.
