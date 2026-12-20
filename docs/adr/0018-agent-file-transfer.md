# ADR-0018: Agent file transfer

- Status: Accepted
- Date: 2026-12-10
- Updated: 2026-12-20; accepted design, rooted transfer manager, checksum commits, caps and lifecycle cancellation

## Context

Operators want to move files to and from monitored hosts without leaving the
dashboard. Agents already maintain an authenticated outbound WebSocket and the
server must never dial an agent (ADR-0002). File transfer is a higher-risk
capability than metrics or processes: it can overwrite data, expose secrets, or
escape an intended directory through `..` or symlinks. Roost also targets a
low-spec server (ADR-0008) and never stages user file content on server disk
(ADR-0004).

## Decision

- **Per-machine allowlist:** `Machine.FileTransferAllowed` (`file_transfer_allowed`)
  is persisted in `control.json`, **false by default**, toggled by an operator
  or admin via `PATCH /api/machines/{id}` (same endpoint as `terminal_allowed`).
  All file endpoints require operator/admin, an allowed machine and an online
  agent; viewers receive 403, disabled machines 403, offline 503.
- **Explicit roots only:** agents expose no directories by default. Effective
  roots are the union of bootstrap roots from repeated `-transfer-root` flags
  and/or `ROOST_TRANSFER_ROOTS` (path-list separator, cleaned absolute
  directories) **plus** editable persisted roots in a 0600 JSON file next to
  the agent log/status (`transfer-roots.json`, overridable with
  `-transfer-roots-file`/`ROOST_TRANSFER_ROOTS_FILE`). The file is edited by
  the agent CLI (`roost-agent transfer-roots list|add|remove|clear`) or remotely
  via operator/admin `GET`/`PUT /api/machines/{id}/files/roots` and the
  dashboard roots editor (available while file transfer is disabled; the agent
  reloads the file live on the next operation). CLI/remote sets validate
  absolute existing directories (max 32) and write atomically; bootstrap
  flags/env remain read-only. Empty roots means transfers fail with
  `outside_roots`. `-transfer-max-bytes` / `ROOST_TRANSFER_MAX_BYTES` defaults
  to **100 MiB** (`100 << 20`) and must be positive (invalid exits 2). Root
  changes are metadata-audited and can expose any directory readable/writable
  by the agent user, so they require operator/admin.
- **Rooted operations via Go `os.Root`:** every list/stat/upload/download
  operation resolves the requested absolute path against the configured roots
  and uses `os.Root` handles, rejecting paths outside roots, `..`, and symlink
  escapes. Upload names reject empty/`.`/`..`, `/`, `\`, NUL and control
  characters. Operations run with the agent user's permissions only.
- **Protocol:** existing authenticated agent WebSocket; JSON envelopes/base64
  chunks of **64 KiB** raw max, one in-flight chunk with explicit sequence and
  acknowledgements. Messages: `file_list`/`file_list_result`,
  `file_stat`/`file_stat_result`, `file_download_start`,
  `file_download_meta`, `file_download_chunk`, `file_upload_start`,
  `file_upload_chunk`, `file_upload_done`, `file_upload_staged`,
  `file_commit`, `file_ack`, `file_done`, `file_error`, `file_cancel`.
  Envelope `ID` correlates transfer/request IDs.
- **Upload commit:** write to a 0600 temp file `.roost-upload-*.tmp` in the
  destination directory, hash and sync; server and agent independently hash the
  stream; agent sends `file_upload_staged`, server verifies SHA-256+size and
  sends `file_commit`. With `overwrite=false` (default; requires explicit
  `overwrite=true`) commit uses `os.Root.Link(temp, dest)` (atomic failure if
  destination exists, then remove temp), preserving existing files even under a
  race; with `overwrite=true` commit uses `os.Root.Rename`. Filesystems without
  hardlink support return an explicit error for no-clobber rather than falling
  back to a racy check. Any error/cancel/agent reset removes temp.
- **Download:** agent validates regular file/size, precomputes SHA-256 while
  reading, sends metadata with checksum/size/name, then streams sequenced chunks
  with EOF on the last chunk while waiting for server acks. The server sets
  `Content-Length`, `Content-Disposition`, `X-Roost-SHA256`, verifies count/hash
  before writing the final chunk, and aborts incomplete on mismatch/cancel.
  Dashboard verifies the received stream with a dependency-free incremental
  pure-JS SHA-256 module (works on plain-HTTP LAN where `crypto.subtle` is not
  available) before saving the Blob.
- **HTTP endpoints:** `GET /api/machines/{id}/files?path=`,
  `GET /api/machines/{id}/files/stat?path=`,
  `GET /api/machines/{id}/files/download?path=`,
  `PUT /api/machines/{id}/files/upload?dir=&name=&overwrite=true|false`
  (raw request body streamed, no multipart staging). Errors map codes
  (`outside_roots`/`invalid` 400, `not_found` 404, `permission` 403, `exists`/
  `cancelled` 409, `too_large` 413, `busy` 429, `io` 502) with JSON
  `{"error","code"}`.
- **Bounds and lifecycle:** one active streaming transfer per machine and four
  server-wide (`maxActiveFileTransfers = 4`, excess 429); bounded 4-envelope
  per-transfer channels and one chunk in flight; no server staging or disk
  writes. Server `fileRegistry` ties each transfer to owner role/JWT expiry and
  cancels active transfers on maintenance enable (non-admin), allowlist disable,
  JWT expiry, agent reset/unregister/disconnect, and browser request abort,
  sending best-effort `file_cancel` so the agent cleans temp. No resume after
  reconnect/restart. List/stat requests are short TTL correlated requests.
- **Audit/logging:** server and agent log transfer metadata only (`machine`,
  `user`/`direction`, `path`, `size`, `result`/error code); never file content or
  data. Dashboard lists/stat/download/upload, progress and cancel via a Files
  modal; overwrite checkbox defaults off; disabled/offline manager actions.
- **Explicitly out of initial scope:** delete, rename, mkdir, recursive folder
  transfer/archives, session resume, server storage/history, binary framing,
  SFTP/SSH, per-root ACLs beyond configured roots and allowlist.

## Consequences

- A successful transfer can overwrite (when explicitly allowed) or expose host
  data inside configured roots; the per-machine allowlist, explicit roots,
  `os.Root` confinement, no-clobber default and agent permissions are the
  primary controls.
- Base64 framing adds roughly one third overhead; transfers are bounded to 64
  KiB chunks, one chunk in flight and one active transfer per machine; server
  memory is bounded by 4 active transfers and small channels.
- `overwrite=false` relies on hardlink support in the destination filesystem
  (common on Linux/macOS/NTFS); unsupported filesystems fail safely with an
  explicit error.
- Windows, macOS and Linux path semantics differ; path validation/root checks
  run on the host using `filepath`/`os.Root`; Windows builds are cross-compiled.
- No new Go dependencies or cgo; dashboard gains a small pure-JS SHA-256 file.

## Alternatives considered

- **SFTP/SSH outside the dashboard** — already possible but does not satisfy
  the integrated workflow.
- **Server-initiated HTTP to the agent** — violates ADR-0002 and requires
  inbound agent ports.
- **Staging uploads on the server** — adds disk use and a second copy of
  potentially sensitive data; rejected.
- **Unrestricted absolute paths** — too dangerous for a browser-exposed
  feature; rejected in favor of configured roots + `os.Root`.
- **Server-computed checksum only / browser skipping verification** — rejected;
  both relays verify and the browser verifies downloads on plain HTTP too.
- **Platform-specific no-replace rename syscalls** — avoided dependency/code
  split; `os.Root.Link` gives atomic no-clobber with stdlib.
- **Unbounded concurrent transfers** — rejected to keep low-spec server memory
  bounded; one per machine/four server-wide.
