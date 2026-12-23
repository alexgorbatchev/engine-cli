---
created_on: 2026-12-23 05:30
last_modified: 2026-12-23 08:00
status: current
---

# Companion remote access

`engine-cli api companion remote` enrolls this computer with the account service of a hosted app, then answers that account's requests for the approved libraries. It is separate from [companion pairing](companion-pairing.md), which needs no account and works only on the same computer. Ending one leaves the other alone.

The process connects out to the service and opens no port. Requests are answered while the process runs, so quitting the desktop companion ends remote use without ending the enrollment.

## Local control

Start the subprocess with private stdin and stdout pipes. It opens no listener.

```sh
engine-cli api companion remote --origin https://music.example.com \
  --library "$HOME/Music/Engine Library"
```

`--ffmpeg` names the FFmpeg program that decodes playback, as for companion pairing. Without it, the process uses `ffmpeg` on `PATH`.

The first stdout line contains `event: "ready"`, a suggested `name` for the computer, and `libraries` with each `key`, `path` and `name`. Send one JSON object per stdin line and read one JSON object per stdout line. Closing stdin stops the process, including a request that is still waiting. The enrollment stays.

| Request | Response |
| --- | --- |
| `{"action":"status"}` | `state` is `off`, `on` or `removed`. When on: `reachable`, `name`, `account`, `libraries` |
| `{"action":"enroll","name":"…"}` | `code`, `expires_at`, `browser_url`. `name` is optional |
| `{"action":"poll"}` | `state` is `pending`, `claimed` with `account`, or `on` |
| `{"action":"approve","account_id":"…","libraries":[{"key":"…","allow_edits":false}]}` | The `on` status |
| `{"action":"libraries","libraries":[…]}` | Replaces the approved libraries and returns the status |
| `{"action":"cancel"}` | `{"cancelled":true}` |
| `{"action":"remove"}` | `{"removed":true,"service_told":true}` |

Show the `account` from `poll` and send `approve` only after the person confirms it. An `email_verified` of false must be shown as unverified. Approval of any other account, or of a library this process did not open, is refused.

A failed action returns an `error` code:

| Code | Meaning |
| --- | --- |
| `remote_unreachable` | The service did not answer. Repeating the action is safe |
| `enrollment_not_found` | The code expired or was replaced |
| `enrollment_account_changed` | The approved account is not the one that claimed the code |
| `enrollment_unavailable`, `device_limit_reached` | The service or the account has no room |
| `device_already_enrolled`, `device_not_enrolled` | The action does not fit the current state. Ask for `status` |
| `library_not_offered`, `libraries_required` | The approval names no library, or one this process did not open |
| `remote_state_unreadable`, `remote_state_unwritable` | The saved credential cannot be used. `remove` deletes it |

## Credential and approvals

The process creates an Ed25519 key when enrollment starts. It keeps the key and the approvals in one file for each hosted origin under `remote-access/` beside the state database, readable only by the current user. Neither the key nor library paths leave the computer, and the key never appears in output.

Every request to the service is signed over the service origin, method, path, a one-use challenge and the body. The service refuses a key after its removal, so enrolling again creates a new one.

The approvals saved here decide what is shared. They are written before the service is told, and a different list on the service is replaced by the local one.

## Answering requests

While the computer is enrolled, the process keeps one WebSocket open to `/api/device/v1/connect`. The service sends browser requests through it as binary frames: a type byte, a 4-byte big-endian stream number and a payload.

| Type | Name | From | Payload |
| --- | --- | --- | --- |
| 1 | `request` | Service | JSON `method`, `path`, `library`, `session`, `headers`, `body` |
| 2 | `response` | Computer | JSON `status`, `headers` |
| 3 | `data` | Computer | 1 to 65,536 response bytes |
| 4 | `end` | Computer | Empty. The response is complete |
| 5 | `cancel` | Both | Empty from the service. A code from the computer |
| 6 | `credit` | Service | 4-byte count of further response bytes the computer may send |

- **Access.** Each request is checked against the approval saved here, whatever the service believes. It then has the same routes, operations and limits as [companion pairing](companion-pairing.md), without browsing for files.
- **Limits.** `method` is `GET`, `HEAD`, `POST` or `DELETE`. `path` starts with `/v1/`. `headers` holds only `Content-Type`, `Range` and `Last-Event-ID`. `body` is at most 64 KiB, and 64 requests may be open. A message that breaks these rules closes the connection with code 1002.
- **Slow browsers.** A response starts with 256 KiB of credit and waits when it runs out. Other responses continue.
- **Jobs.** A job belongs to the browser session and library that started it. The same browser can read it after a reconnect. Every other session gets `unknown_job`.
- **Incomplete responses.** A response that stops early ends with `cancel`, never with `end`.

A `cancel` from the computer carries one of these codes:

| Code | Meaning |
| --- | --- |
| `library_not_shared` | The library is not approved, or its approval was withdrawn |
| `library_read_only` | Editing was withdrawn while the request was open |
| `request_failed` | The request stopped before its response was complete |

### Sleep and lost connections

The process pings a quiet connection and gives it up after about 25 seconds without an answer. It reconnects after 1 second, doubling to 30 seconds. It never repeats a request. A connection that was silent for more than a minute is dropped with whatever arrived on it, because the service has already reported those requests as failed. An edit sent to a sleeping computer is therefore not made when it wakes.

If another process on this computer connects with the same credential, this one waits five minutes before it tries again.

## Ending remote access

`remove` disconnects at once and deletes the credential even when the service cannot be reached. `service_told` is then false, and the account keeps listing an unusable computer until its owner removes it there.

When the owner removes the computer from the account, the service closes the connection with code 4403. The process then ends every open request and deletes the credential, and the next `status` reports `removed`. A computer that was asleep or offline learns this when it next connects. Being offline never ends an enrollment. Neither action changes a library, its history or local pairing.
