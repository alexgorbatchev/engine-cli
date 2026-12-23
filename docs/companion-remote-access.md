---
created_on: 2026-12-23 05:30
last_modified: 2026-12-23 05:30
status: current
---

# Companion remote access

`engine-cli api companion remote` enrolls this computer with the account service of a hosted app. It is separate from [companion pairing](companion-pairing.md), which needs no account and works only on the same computer. Ending one leaves the other alone.

Enrollment registers the computer and the libraries its owner approved. This release does not yet carry library requests from other devices.

## Local control

Start the subprocess with private stdin and stdout pipes. It opens no listener.

```sh
engine-cli api companion remote --origin https://music.example.com \
  --library "$HOME/Music/Engine Library"
```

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

## Ending remote access

`remove` deletes the credential even when the service cannot be reached. `service_told` is then false, and the account keeps listing an unusable computer until its owner removes it there.

When the owner removes the computer from the account, the next `status`, `libraries` or enrollment request deletes the credential and reports `removed`. Being offline never ends an enrollment. Neither action changes a library, its history or local pairing.
