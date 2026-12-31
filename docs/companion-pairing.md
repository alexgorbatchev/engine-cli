# Companion pairing

Pairing works only on the same computer and needs no account. To reach a library from another device, see [companion remote access](companion-remote-access.md).

The hosted page serves the application over HTTPS. Its browser session makes requests directly to Engine CLI on the user's device. Engine CLI opens the selected library and streams its media from the local filesystem. The web host can serve static assets for this flow.

## Local control

Start the subprocess with private stdin and stdout pipes. Pass existing Engine library directories selected on the device.

```sh
engine-cli api companion --origin https://music.example.com \
  --library "$HOME/Music/Engine Library"
```

The first stdout line contains `event: "ready"`, the loopback `url`, and `libraries`, an array of local `key` and `path` pairs. `--port` selects a fixed port when the controller needs one. By default the operating system allocates an available port. Companion startup leaves intake watchers and standalone library discovery preferences alone. Closing stdin closes the listener and invalidates grants.

Send one JSON object per stdin line and read one JSON object per stdout line. Keep these pipes private to the desktop controller.

| Request | Response |
| --- | --- |
| `{"action":"approve","library_key":"…","allow_edits":false,"allow_fetch":false}` | `{"code":"…"}` for an open library |
| `{"action":"sessions"}` | `{"sessions":[…]}` with each active session's `id`, `library_key`, `allow_edits`, and `expires_at`, plus `allow_fetch` when granted and `browser` when its name is recognized |
| `{"action":"revoke","session_id":"…"}` | `{"revoked":true}` when the session was active |

Approve after the user selects the library and scope. Display the resulting code in the controller. Codes work once and expire after five minutes. Pairing refusal returns an `error` field.

During a managed update, send `{"action":"stop_for_update"}` to receive the active approvals as a private handoff and stop the subprocess. Start the replacement on the same port with the same origin and library, then send `{"action":"resume_after_update","restart":…}` with that handoff. Existing browser tabs can continue with their paired library access until expiry or revocation. Hold the handoff in memory and pass it only through the private pipes. Closing the controller outside the managed update ends its grants and requires a new approval.

A controller that supports browsing can set `"allow_browse":true` in its private `approve` request after the user explicitly approves browsing the locations configured on that Engine process. The editing permission is independent. After a listener restart, request new browse approval because the configured locations may have changed.

## Browser requests

`GET /v1/companion/version` reports the protocol and installed engine and desktop versions to the configured browser origin before pairing. The desktop controller can run `engine-cli api companion version` before opening a library and require its expected protocol with `--require-protocol`.

Playback decodes with the `ffmpeg` on PATH. A desktop app that carries its own passes the program's full path with `--ffmpeg`. No other browser operation runs FFmpeg.

Use the ready message's `url` as the API base. Send `POST /v1/companion/pair` with `Content-Type: application/json` and `{"code":"…"}`. The authorized origin receives `token`, `library_key`, `allow_edits`, and `expires_at`. Use `Authorization: Bearer <token>` for subsequent requests, including PCM windows, artwork, and job event streams. The browser should keep this credential no longer than the tab that paired: in memory, or in session storage so that a reload resumes it. Codes and grants travel in bodies or headers. The companion requires the configured HTTPS `Origin`, its exact loopback `Host`, and a loopback connection.

Chrome is the only supported browser. It asks the person before a public site can reach a loopback address. It opens its connection before asking, so the listener waits up to five minutes for the first request on a connection. A request body must arrive within 15 seconds. Other browsers are not refused. Safari 26.6.2 blocks these requests from an HTTPS page without contacting the listener and has no permission to grant.

`GET /v1/libraries` returns the selected library with its usual Engine metadata, including its local path. `GET /v1/operations` describes the permitted operations and parameters. Use the selected library's returned URL for tracks, playlists, audio, artwork, beatgrids, saved performance, PCM, and jobs. Audio range requests use the usual partial-content response. Job and PCM identifiers are scoped to the issuing session. Media endpoints resolve only paths referenced by the selected library.

A browse-enabled grant can call `GET /v1/libraries/{key}/system/browse` for the paired library. It can see only the [approved locations](http-api.md#approved-import-and-export-locations) and their eligible entries. Import and export execution permissions are separate.

Every grant can open the library's playlists with `playlist.inspect`, and its smart playlists with `smartlist.get` and `smartlist.tracks`.

For a grant approved with editing, `track.update` accepts a numeric track ID in `identifier` and `rating_stars`. Engine Desktop protection, snapshots, and history are applied by the existing operation. Review `library.undo` with `{"id":"…","dry_run":true}` using the resulting job's `history_id`. Apply with the same `id` and the returned `plan_token`. For rating edits, Undo is limited to the session's own successful edits while the corresponding jobs are retained; its own undo can be undone the same way, which is Redo. Both preview and apply reject a library override or `force`. Tool installation, arbitrary filesystem operations, and library switching require the local API or controller as appropriate.

A grant approved with `"allow_fetch":true`, which requires `allow_edits`, can also fetch the tracks of a mix. Ask the user for it in words that say the browser downloads audio and adds it to the collection. It permits `mix.candidates`, `mix.inspect`, and `mix.fetch`, without `candidates` retry sources and without installing tools: `auto_install` is accepted only as `false`, so the download tools must already be set up on the computer. It also permits `playlist.create` at the top level for the destination playlist. `library.undo` then covers the session's own mix fetches and playlists as well as its ratings. The session can also redo what it undid, by reviewing and applying `library.undo` with the undo job's `history_id`. Downloads that stay in Staging are managed on the computer, not from the paired browser. Remote access never grants fetching.

An edit-enabled grant can read `GET /v1/libraries/{key}/system/check?checks=engine_desktop` to observe the current write barrier. The response omits process identifiers. Engine CLI still checks Desktop again on each write.

Sessions expire after 12 hours. Revocation immediately invalidates future requests and cancels active HTTP responses. An already accepted edit retains Engine's usual recovery and history semantics. `api serve` remains the separate command for a trusted local client that needs the full API.
