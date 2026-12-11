# ADR-0018: Agent file transfer (proposed)

- Status: Proposed
- Date: 2026-12-10

## Context

Operators want to move files to and from monitored hosts without leaving the
dashboard. Agents already maintain an authenticated outbound WebSocket and the
server must never dial an agent (ADR-0002). File transfer is a higher-risk
capability than metrics or processes: it can overwrite data, expose secrets, or
escape an intended directory through `..` or symlinks.

This ADR records the design constraints before implementation; the feature is
in the P2 roadmap and is not part of the current build.

## Proposed decision

- Add per-machine `file_transfer_allowed`, **default off**, analogous to the
  terminal allowlist. Only an authenticated dashboard user on an enabled machine
  may start a transfer.
- Stream file chunks through the existing authenticated agent WebSocket using
  correlated request/session IDs. No file is staged on the server; chunks are
  relayed in memory with bounded queues and backpressure.
- Start with a configurable chunk size (target 64 KiB) and a configurable maximum
  file size. Base64 envelope overhead is accepted initially; a dedicated binary
  relay is a later optimization if needed.
- Provide list/stat, download, upload, progress, and cancel. Uploads write to a
  temporary file in the destination directory, sync, then rename into place.
  Verify a SHA-256 checksum end to end.
- Resolve paths against explicitly configured transfer roots. Reject absolute
  paths outside those roots, `..` traversal, and symlink escapes; operate with
  the agent user's permissions only. A path may be a file or directory according
  to the operation.
- Keep the server stateless: no file cache, no resume state, and no content
  logging. Audit only metadata (machine, user, path, direction, size, result).
- Initial scope has no resume after reconnect and no directory recursion beyond
  an explicit selection.

## Consequences

- A successful transfer can overwrite or expose host data within the configured
  roots; the per-machine allowlist and path policy are the primary controls.
- Large transfers consume agent and server memory/bandwidth; queues and file
  size must be bounded.
- Base64 framing adds roughly one third to transfer size until a binary relay is
  added.
- Windows, macOS, and Linux path semantics differ; path validation needs
  platform-specific tests.
- The server remains unable to initiate connections and needs no new inbound
  ports.

## Alternatives considered

- **SFTP/SSH outside the dashboard** — already possible but does not satisfy the
  integrated workflow.
- **Server-initiated HTTP to the agent** — violates ADR-0002 and requires
  inbound agent ports.
- **Staging uploads on the server** — adds disk use and a second copy of
  potentially sensitive data.
- **Unrestricted absolute paths** — too dangerous for a browser-exposed feature.
